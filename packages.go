package themes

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/hmmdlthf/golaravel/pkg/ai/photoprompt"
)

// ThemePackage is a theme shipped as files: theme.json (name, category,
// preview image, defaults), optional theme.css (extra CSS) and optional
// "<slot>.html" templates. Packages become platform starter themes through
// Engine.SeedThemes.
type ThemePackage struct {
	Slug            string        `json:"slug"`
	Name            string        `json:"name"`
	Description     string        `json:"description"`
	Category        string        `json:"category"`
	AuthorName      string        `json:"author"`
	PreviewImageURL string        `json:"preview_image_url"`
	Defaults        ThemeDefaults `json:"defaults"`
	// Slots maps slot names to template source (from "<slot>.html").
	Slots map[string]string `json:"-"`
}

// Hash identifies a package's content, to tell whether a seeded theme is
// out of date.
func (p ThemePackage) Hash() string {
	h := sha256.New()
	b, _ := json.Marshal(struct {
		P ThemePackage
		S map[string]string
	}{p, p.Slots})
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// LoadPackages reads every directory under root in fsys that holds a
// theme.json. The directory name is the slug unless theme.json sets one.
func LoadPackages(fsys fs.FS, root string) ([]ThemePackage, error) {
	entries, err := fs.ReadDir(fsys, root)
	if err != nil {
		return nil, err
	}
	var out []ThemePackage
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := path.Join(root, e.Name())
		raw, err := fs.ReadFile(fsys, path.Join(dir, "theme.json"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var p ThemePackage
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, fmt.Errorf("themes: %s/theme.json: %w", dir, err)
		}
		if p.Slug == "" {
			p.Slug = e.Name()
		}
		if css, err := fs.ReadFile(fsys, path.Join(dir, "theme.css")); err == nil {
			p.Defaults.CSS = strings.TrimSpace(string(css))
		}
		files, _ := fs.ReadDir(fsys, dir)
		for _, f := range files {
			name := f.Name()
			if f.IsDir() || !strings.HasSuffix(name, ".html") {
				continue
			}
			src, err := fs.ReadFile(fsys, path.Join(dir, name))
			if err != nil {
				return nil, err
			}
			if p.Slots == nil {
				p.Slots = map[string]string{}
			}
			p.Slots[strings.TrimSuffix(name, ".html")] = string(src)
		}
		if p.Name == "" {
			return nil, fmt.Errorf("themes: %s/theme.json has no name", dir)
		}
		keys := map[string]bool{}
		for _, st := range p.Defaults.PhotoStyles {
			if st.Key == "" || st.Name == "" || keys[st.Key] {
				return nil, fmt.Errorf("themes: %s/theme.json: photo style %q needs its own key and a name", dir, st.Key)
			}
			keys[st.Key] = true
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

// SystemThemeStore is implemented by stores that can seed platform themes
// (store/postgres.Store does).
type SystemThemeStore interface {
	FindSystemTheme(ctx context.Context, slug string) (*Theme, error)
	SetActiveVersion(ctx context.Context, themeID int64, version int) error
}

// SeedResult reports one package of a seeding run.
type SeedResult struct {
	Slug    string `json:"slug"`
	ThemeID int64  `json:"theme_id"`
	Action  string `json:"action"` // created, updated, unchanged, skipped
	// Errors are slot validation errors; such slots are stored but not
	// used (the host's default template renders instead).
	Errors []string `json:"errors,omitempty"`
}

// SeedThemes creates each package as a platform starter theme (no owner,
// public, approved, read-only for workspaces) when no system theme has its
// slug yet. Existing ones are left alone unless update is true and the
// package changed: then its content is stored as a new version and made
// active, so installs that follow the active version get it.
func (e *Engine) SeedThemes(ctx context.Context, pkgs []ThemePackage, update bool) ([]SeedResult, error) {
	sys, ok := e.cfg.Store.(SystemThemeStore)
	if !ok {
		return nil, fmt.Errorf("themes: the store cannot seed system themes")
	}
	var out []SeedResult
	for _, p := range pkgs {
		res := SeedResult{Slug: p.Slug}
		existing, err := sys.FindSystemTheme(ctx, p.Slug)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return out, err
		}
		hash := p.Hash()
		version := 1
		var th *Theme
		switch {
		case existing == nil:
			th, err = e.cfg.Store.CreateTheme(ctx, Theme{
				AuthorName: p.AuthorName, Name: p.Name, Slug: p.Slug, Description: p.Description,
				PreviewImageURL: p.PreviewImageURL, ContractVersion: e.cfg.Contract.Version,
				Visibility: VisibilityPublic, ModerationStatus: ModerationApproved,
				ActiveVersion: 1, DraftVersion: 1, IsSystem: true, Category: p.Category,
				Defaults: withHash(p.Defaults, hash),
			})
			if err != nil {
				return out, fmt.Errorf("themes: seed %s: %w", p.Slug, err)
			}
			res.Action = "created"
		case !update:
			res.ThemeID, res.Action = existing.ID, "skipped"
			out = append(out, res)
			continue
		case existing.Defaults.CSSVars["--theme-package"] == hash:
			res.ThemeID, res.Action = existing.ID, "unchanged"
			out = append(out, res)
			continue
		default:
			th = existing
			version = existing.ActiveVersion + 1
			th.Name, th.Description, th.PreviewImageURL, th.Category = p.Name, p.Description, p.PreviewImageURL, p.Category
			th.Defaults = withHash(p.Defaults, hash)
			if th, err = e.cfg.Store.UpdateTheme(ctx, *th); err != nil {
				return out, fmt.Errorf("themes: seed %s: %w", p.Slug, err)
			}
			res.Action = "updated"
		}
		res.ThemeID = th.ID
		for slot, src := range p.Slots {
			val := e.Validate(slot, src, VisibilityPublic)
			if !val.Passed {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %s", slot, strings.Join(val.Errors, "; ")))
			}
			if _, err := e.cfg.Store.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: version, SlotName: slot,
				HTMLContent: src, ValidationPassed: val.Passed, ValidationErrors: val.Errors}); err != nil {
				return out, fmt.Errorf("themes: seed %s/%s: %w", p.Slug, slot, err)
			}
		}
		if version > 1 {
			if err := sys.SetActiveVersion(ctx, th.ID, version); err != nil {
				return out, err
			}
		}
		e.InvalidateTheme(th.ID)
		out = append(out, res)
	}
	return out, nil
}

// withHash records the package hash among the CSS variables (harmless as a
// custom property) so a later seeding run can tell whether it changed.
func withHash(d ThemeDefaults, hash string) ThemeDefaults {
	vars := make(map[string]string, len(d.CSSVars)+1)
	for k, v := range d.CSSVars {
		vars[k] = v
	}
	vars["--theme-package"] = hash
	d.CSSVars = vars
	return d
}

// Seeder seeds packages through an engine; it satisfies golaravel's
// database.Seeder (Seed(ctx, client any) error), so a host can run it with
// its other seeders.
type Seeder struct {
	Engine   *Engine
	Packages []ThemePackage
	Update   bool
	// Report, when set, receives the results.
	Report func([]SeedResult)
}

// Seed runs SeedThemes.
func (s Seeder) Seed(ctx context.Context, _ any) error {
	res, err := s.Engine.SeedThemes(ctx, s.Packages, s.Update)
	if s.Report != nil {
		s.Report(res)
	}
	return err
}

// InstallOptions tune Engine.Install.
type InstallOptions struct {
	// ApplyDefaults also applies the theme's default sections (through
	// Config.OnInstall); its CSS variables are always copied.
	ApplyDefaults bool
}

// Install makes themeID the workspace's storefront theme at its active
// version, copies the theme's CSS variables to the install (where the host
// may let the workspace override them) and calls Config.OnInstall so the
// host can apply the theme's default sections.
func (e *Engine) Install(ctx context.Context, tenantID string, themeID int64, opts InstallOptions) (*Theme, error) {
	th, err := e.cfg.Store.GetTheme(ctx, themeID)
	if err != nil {
		return nil, err
	}
	ver := th.ActiveVersion
	if ver <= 0 {
		return nil, fmt.Errorf("themes: %s is not published yet", th.Name)
	}
	vars := map[string]string{}
	for k, v := range th.Defaults.CSSVars {
		vars[k] = v
	}
	// System themes follow their active version (updates reach installs);
	// a workspace's own theme stays pinned to what it published.
	pinned := ver
	if th.IsSystem {
		pinned = 0
	}
	if err := e.cfg.Store.SetInstall(ctx, ThemeInstall{TenantID: tenantID, ThemeID: th.ID, PinnedVersion: pinned, CustomCSSVars: vars}); err != nil {
		return nil, err
	}
	if e.cfg.OnInstall != nil {
		if err := e.cfg.OnInstall(ctx, tenantID, *th, opts); err != nil {
			return th, err
		}
	}
	return th, nil
}

// Uninstall returns the workspace to the host's default design.
func (e *Engine) Uninstall(ctx context.Context, tenantID string) error {
	return e.cfg.Store.ClearInstall(ctx, tenantID)
}

// InstalledStyle returns the workspace's installed theme's CSS variables
// and extra CSS as one safe <style> body (empty when nothing is
// installed). Hosts put it after their own stylesheet.
func (e *Engine) InstalledStyle(ctx context.Context, tenantID string) template.CSS {
	th, vars, err := e.InstalledTheme(ctx, tenantID)
	if err != nil || th == nil {
		return ""
	}
	return StyleCSS(vars, th.Defaults.CSS)
}

// InstalledTheme returns the workspace's installed theme and its CSS
// variables with the workspace's own values applied. The theme is nil when
// none is installed.
func (e *Engine) InstalledTheme(ctx context.Context, tenantID string) (*Theme, map[string]string, error) {
	if e.cfg.Store == nil || tenantID == "" {
		return nil, nil, nil
	}
	inst, err := e.cfg.Store.GetInstall(ctx, tenantID)
	if errors.Is(err, ErrNotFound) || (err == nil && inst == nil) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	th, err := e.cfg.Store.GetTheme(ctx, inst.ThemeID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	vars := map[string]string{}
	for k, v := range th.Defaults.CSSVars {
		vars[k] = v
	}
	for k, v := range inst.CustomCSSVars {
		vars[k] = v
	}
	return th, vars, nil
}

// PhotoStyles returns how the workspace's product photos should look: the
// styles of th (its theme from InstalledTheme, or nil), else those of
// Config.PhotoStyles. Themes seeded before a package had styles get them
// from there too.
func (e *Engine) PhotoStyles(ctx context.Context, tenantID string, th *Theme) []photoprompt.Style {
	if th != nil && len(th.Defaults.PhotoStyles) > 0 {
		return th.Defaults.PhotoStyles
	}
	if e.cfg.PhotoStyles == nil {
		return nil
	}
	return e.cfg.PhotoStyles(ctx, tenantID, th)
}

var (
	reCSSVarName = regexp.MustCompile(`^--[a-zA-Z0-9-]{1,60}$`)
	reCSSBad     = regexp.MustCompile(`(?i)</style|<script|expression\s*\(|javascript:|@import|behavior\s*:`)
)

// MaxThemeCSS is the most extra CSS a theme may carry, in bytes.
const MaxThemeCSS = 64 << 10

// CheckStyle returns what StyleCSS would leave out of vars and css, in
// words for whoever wrote them (nil when everything is used).
func CheckStyle(vars map[string]string, css string) []string {
	var errs []string
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !reCSSVarName.MatchString(k) {
			errs = append(errs, fmt.Sprintf("css_vars: %q is not a variable name such as --accent", k))
		} else if v := strings.TrimSpace(vars[k]); v == "" || badCSSVar(v) {
			errs = append(errs, fmt.Sprintf("css_vars: %s needs a plain value, without { } ; < > or \\", k))
		}
	}
	if len(css) > MaxThemeCSS {
		errs = append(errs, fmt.Sprintf("css is %d bytes; the most is %d", len(css), MaxThemeCSS))
	}
	if badCSS(css) {
		errs = append(errs, "css must not contain < or @import, expression(), javascript: or behavior:; load fonts with @font-face")
	}
	return errs
}

func badCSSVar(v string) bool { return strings.ContainsAny(v, "{};<>\\") || reCSSBad.MatchString(v) }

func badCSS(css string) bool { return strings.Contains(css, "<") || reCSSBad.MatchString(css) }

// SaveStyle replaces a theme's own CSS variables and extra CSS. They are
// not versioned: where the theme is installed they show at once, also over
// the copies Install made of the old variables (values a workspace set
// itself stay). Check them with CheckStyle first.
func (e *Engine) SaveStyle(ctx context.Context, tenantID string, themeID int64, vars map[string]string, css string) (th *Theme, live bool, err error) {
	cur, err := e.cfg.Store.GetTheme(ctx, themeID)
	if err != nil {
		return nil, false, err
	}
	next, old := *cur, cur.Defaults.CSSVars
	next.Defaults.CSSVars, next.Defaults.CSS = vars, strings.TrimSpace(css)
	if th, err = e.cfg.Store.UpdateTheme(ctx, next); err != nil {
		return nil, false, err
	}
	e.InvalidateTheme(themeID)
	inst, err := e.cfg.Store.GetInstall(ctx, tenantID)
	if errors.Is(err, ErrNotFound) || (err == nil && (inst == nil || inst.ThemeID != themeID)) {
		return th, false, nil
	}
	if err != nil {
		return th, false, err
	}
	kept := map[string]string{}
	for k, v := range inst.CustomCSSVars {
		if old[k] != v {
			kept[k] = v
		}
	}
	if len(kept) == len(inst.CustomCSSVars) {
		return th, true, nil
	}
	upd := *inst
	upd.CustomCSSVars = kept
	return th, true, e.cfg.Store.SetInstall(ctx, upd)
}

// StyleCSS builds a stylesheet body from custom properties (written on
// :root) and extra CSS. Variable names must look like --name; values and
// CSS that could break out of <style> or load code are dropped.
func StyleCSS(vars map[string]string, css string) template.CSS {
	var b strings.Builder
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		b.WriteString(":root{")
		for _, k := range keys {
			v := strings.TrimSpace(vars[k])
			if !reCSSVarName.MatchString(k) || v == "" || badCSSVar(v) {
				continue
			}
			b.WriteString(k + ":" + v + ";")
		}
		b.WriteString("}")
	}
	if css = strings.TrimSpace(css); css != "" && !badCSS(css) {
		b.WriteString("\n" + css)
	}
	return template.CSS(b.String()) //nolint:gosec // sanitised above
}
