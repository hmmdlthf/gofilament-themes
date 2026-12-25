package themesfilament

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// ResourceOptions connect the theme screens to the host panel.
type ResourceOptions struct {
	Engine *themes.Engine
	// Group is the navigation group (e.g. "Online store").
	Group string
	// SortBase orders the screens in the group (My Themes, Theme Gallery
	// get SortBase and SortBase+1).
	SortBase int
	// Entitled reports whether the workspace may use themes (plan, add-on).
	Entitled func(ctx *filament.Context) bool
	// Can reports whether the user may "view" or "update" themes.
	Can func(ctx *filament.Context, action string) bool
	// Tenant returns the workspace, its partner (for partner themes) and
	// the author name of new themes.
	Tenant func(ctx *filament.Context) (tenantID, partnerID, author string)
	// BaseURL returns the storefront origin preview links open on; default
	// the request's own origin (the panel runs on the workspace's host).
	BaseURL func(ctx *filament.Context) string
	// SectionsLabel names what "apply the theme's sections" replaces, for
	// the install form (default "homepage sections").
	SectionsLabel string
	// ThumbnailField is the upload field of a theme's picture in My Themes;
	// default an image upload on the public disk under "themes". The value
	// is kept in Theme.PreviewImageURL: a stored path or a link.
	ThumbnailField func(name string) forms.Component
	// ThumbnailURL turns that value into a link to show; default the public
	// disk's link for a stored path, and links as they are.
	ThumbnailURL func(value string) string
}

// ThemeRow is the panel projection of a theme.
type ThemeRow struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Description string `json:"description"`
	Category    string `json:"category"`
	AuthorName  string `json:"author_name"`
	// PreviewImageURL is the theme's picture as stored, Thumbnail the link
	// to show it, with its host (the panel may be an app).
	PreviewImageURL  string `json:"preview_image_url"`
	Thumbnail        string `json:"thumbnail"`
	Visibility       string `json:"visibility"`
	ModerationStatus string `json:"moderation_status"`
	ActiveVersion    int    `json:"active_version"`
	DraftVersion     int    `json:"draft_version"`
	InstallCount     int    `json:"install_count"`
	IsSystem         bool   `json:"is_system"`
	HasSections      bool   `json:"has_sections"`
	// Installed is true for the theme the workspace's storefront uses now.
	Installed bool `json:"installed"`
	// Compatibility summarises a re-check against the current contract
	// (own themes only).
	Compatibility string `json:"compatibility"`
	// State is who sees an own theme and what needs attention, in one line.
	State      string `json:"state"`
	PreviewURL string `json:"preview_url"`
}

func toRow(t themes.Theme) *ThemeRow {
	author := t.AuthorName
	if t.IsSystem && author == "" {
		author = "Starter theme"
	}
	return &ThemeRow{ID: t.ID, Name: t.Name, Slug: t.Slug, Description: t.Description, Category: t.Category,
		AuthorName: author, PreviewImageURL: t.PreviewImageURL, Visibility: string(t.Visibility),
		ModerationStatus: string(t.ModerationStatus), ActiveVersion: t.ActiveVersion, DraftVersion: t.DraftVersion,
		InstallCount: t.InstallCount, IsSystem: t.IsSystem, HasSections: len(t.Defaults.Sections) > 0}
}

func (o ResourceOptions) ready(ctx *filament.Context) bool {
	return o.Engine != nil && o.Engine.Store() != nil && ctx != nil && (o.Entitled == nil || o.Entitled(ctx))
}

func (o ResourceOptions) can(ctx *filament.Context, action string) bool {
	return o.ready(ctx) && (o.Can == nil || o.Can(ctx, action))
}

func (o ResourceOptions) tenant(ctx *filament.Context) (string, string, string) {
	if o.Tenant == nil || ctx == nil {
		return "", "", ""
	}
	return o.Tenant(ctx)
}

func (o ResourceOptions) base(ctx *filament.Context) string {
	if o.BaseURL != nil {
		return o.BaseURL(ctx)
	}
	if ctx == nil || ctx.Context == nil || ctx.Context.Request == nil {
		return ""
	}
	return requestOrigin(ctx.Context.Request)
}

func requestOrigin(r *http.Request) string {
	scheme := "https"
	if r.TLS == nil && !strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "http"
	}
	return scheme + "://" + r.Host
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

// thumbnail is the link to show a theme's picture ("" when it has none).
func (o ResourceOptions) thumbnail(value, origin string) string {
	link := ""
	if o.ThumbnailURL != nil {
		link = o.ThumbnailURL(value)
	} else {
		link = publicURL("public", value)
	}
	if strings.HasPrefix(link, "/") && !strings.HasPrefix(link, "//") {
		link = strings.TrimSuffix(origin, "/") + link
	}
	return link
}

// thumbnailField is the upload field of the theme's picture.
func (o ResourceOptions) thumbnailField() forms.Component {
	if o.ThumbnailField != nil {
		return o.ThumbnailField("preview_image_url")
	}
	// a copy of the theme shows the same file, so a replaced one is kept
	return forms.ImageUpload("preview_image_url").Label("Thumbnail").Directory("themes").KeepReplacedFiles().
		AcceptedFileTypes("image/png", "image/jpeg", "image/webp")
}

// state sums up an own theme for its card: who sees it, and what needs
// attention.
func (r *ThemeRow) state() string {
	var parts []string
	switch themes.Visibility(r.Visibility) {
	case themes.VisibilityPublic:
		switch themes.ModerationStatus(r.ModerationStatus) {
		case themes.ModerationApproved:
			parts = append(parts, "Public")
		case themes.ModerationRejected:
			parts = append(parts, "Public, not approved")
		default:
			parts = append(parts, "Public after review")
		}
	case themes.VisibilityPartner:
		parts = append(parts, "Partner")
	default:
		parts = append(parts, "Private")
	}
	if r.ActiveVersion == 0 {
		parts = append(parts, "not published yet")
	}
	if strings.Contains(r.Compatibility, "slot(s)") {
		parts = append(parts, r.Compatibility)
	}
	return strings.Join(parts, " · ")
}

// decorate marks the installed theme, signs a preview link per row and, for
// own themes, re-checks them against the current contract.
func (o ResourceOptions) decorate(ctx *filament.Context, rows []*ThemeRow, checkCompat bool) {
	if !o.ready(ctx) || len(rows) == 0 {
		return
	}
	tid, _, _ := o.tenant(ctx)
	goCtx := ctx.GoContext()
	var installed int64
	if tid != "" {
		if inst, err := o.Engine.Store().GetInstall(goCtx, tid); err == nil && inst != nil {
			installed = inst.ThemeID
		}
	}
	base := o.base(ctx)
	for _, r := range rows {
		r.Thumbnail = o.thumbnail(r.PreviewImageURL, base)
		r.Installed = installed > 0 && r.ID == installed
		if tid != "" {
			r.PreviewURL = themes.SignPreviewURL(base+"/", r.ID, tid, 30*time.Minute, o.Engine.PreviewSecret())
		}
		if checkCompat {
			if chk, err := o.Engine.CheckTheme(goCtx, r.ID, 0); err == nil {
				r.Compatibility = chk.Summary()
			}
			r.State = r.state()
		}
	}
}

func installedColumn() tables.ColumnRenderer[*ThemeRow] {
	return tables.BadgeColumn[*ThemeRow]("installed").Label("Storefront").
		Colors(map[string]string{"true": "success", "false": "gray"}).
		Labels(map[string]string{"true": "In use", "false": "Not in use"})
}

// rowActions: preview on the live store, use it (optionally with its
// sections), go back to the default design, and (gallery) copy it.
func (o ResourceOptions) rowActions(gallery bool) []*tables.TableAction[*ThemeRow] {
	canManage := func(ctx context.Context) bool {
		return o.can(filament.FromContext(ctx), "update")
	}
	tenantOf := func(ctx context.Context) (string, string, string, error) {
		fc := filament.FromContext(ctx)
		if !o.can(fc, "update") {
			return "", "", "", fmt.Errorf("you need permission to change the store's design")
		}
		tid, pid, author := o.tenant(fc)
		if tid == "" {
			return "", "", "", fmt.Errorf("no workspace")
		}
		return tid, pid, author, nil
	}
	sections := o.SectionsLabel
	if sections == "" {
		sections = "homepage sections"
	}
	acts := []*tables.TableAction[*ThemeRow]{
		tables.Action[*ThemeRow]("preview").Label("Preview").Icon("eye").
			Visible(func(r *ThemeRow) bool { return r.PreviewURL != "" }).
			URL(func(r *ThemeRow) string { return r.PreviewURL }),
		tables.Action[*ThemeRow]("install").Label("Use on storefront").Icon("check-circle").Color("primary").
			Visible(func(r *ThemeRow) bool { return !r.Installed && r.ActiveVersion > 0 }).
			VisibleUsing(func(ctx context.Context, _ *ThemeRow) bool { return canManage(ctx) }).
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(forms.Toggle("apply_sections").
					Label("Also use the theme's suggested " + sections).
					HelperText("Replaces your current " + sections + ". Leave off to keep them.").Default(false))
			}).
			Handle(func(ctx context.Context, r *ThemeRow, data map[string]any) error {
				tid, _, _, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				apply, _ := data["apply_sections"].(bool)
				_, err = o.Engine.Install(ctx, tid, r.ID, themes.InstallOptions{ApplyDefaults: apply})
				return err
			}).SuccessMessage("Theme is now used on your storefront"),
		tables.Action[*ThemeRow]("use_default").Label("Use default design").Icon("arrow-uturn-left").Color("gray").
			Visible(func(r *ThemeRow) bool { return r.Installed }).
			VisibleUsing(func(ctx context.Context, _ *ThemeRow) bool { return canManage(ctx) }).
			RequiresConfirmation().
			Handle(func(ctx context.Context, _ *ThemeRow, _ map[string]any) error {
				tid, _, _, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				return o.Engine.Uninstall(ctx, tid)
			}).SuccessMessage("Storefront uses the default design again; the theme is kept"),
	}
	if gallery {
		acts = append(acts, tables.Action[*ThemeRow]("fork").Label("Copy to My Themes").Icon("document-duplicate").
			VisibleUsing(func(ctx context.Context, _ *ThemeRow) bool { return canManage(ctx) }).
			Handle(func(ctx context.Context, r *ThemeRow, _ map[string]any) error {
				tid, pid, author, err := tenantOf(ctx)
				if err != nil {
					return err
				}
				vis := themes.VisibilityPrivate
				if !o.Engine.CanUsePrivateThemes(ctx) {
					vis = themes.VisibilityPublic
				}
				_, err = o.Engine.Store().ForkTheme(ctx, r.ID, tid, pid, author, "", vis)
				return err
			}).SuccessMessage("Copied to My Themes, where you can edit it"))
	}
	return acts
}

func parseID(id string) (int64, error) { return strconv.ParseInt(id, 10, 64) }

// MyThemes lists (as image cards), creates, edits and deletes the workspace's
// own themes.
func MyThemes(o ResourceOptions) *filament.BaseResource[*ThemeRow] {
	res := filament.NewResource[*ThemeRow]("themes")
	res.ModelName("Theme").PluralModelName("My Themes").
		NavigationGroup(o.Group).NavigationSort(o.SortBase).NavigationIcon("sparkles").
		Pagination(24).PerPageOptions(12, 24, 48)
	res.ContentGrid(260)
	res.RecordID(func(r *ThemeRow) string { return strconv.FormatInt(r.ID, 10) })
	res.CanViewAny(func(ctx *filament.Context) bool { return o.can(ctx, "view") }).
		CanView(func(ctx *filament.Context, _ *ThemeRow) bool { return o.can(ctx, "view") }).
		CanCreate(func(ctx *filament.Context) bool { return o.can(ctx, "update") }).
		CanEdit(func(ctx *filament.Context, _ *ThemeRow) bool { return o.can(ctx, "update") }).
		CanDelete(func(ctx *filament.Context, _ *ThemeRow) bool { return o.can(ctx, "update") }).
		CanDeleteAny(func(ctx *filament.Context) bool { return o.can(ctx, "update") })

	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Theme").Schema(
				forms.Grid(2).Schema(
					forms.TextInput("name").Label("Name").Required().MaxLength(150),
					forms.TextInput("slug").Label("Slug").MaxLength(160),
					forms.Select("visibility").Label("Visibility").OptionList(
						forms.Option{Value: string(themes.VisibilityPrivate), Label: "Private (this store only)"},
						forms.Option{Value: string(themes.VisibilityPublic), Label: "Public (community library, after review)"},
						forms.Option{Value: string(themes.VisibilityPartner), Label: "Partner / reseller only"},
					).Default(string(themes.VisibilityPrivate)).Required(),
				),
				forms.Textarea("description").Label("Description").Rows(2),
				o.thumbnailField(),
			),
		)
	})

	res.Table(func(t *tables.Table[*ThemeRow]) *tables.Table[*ThemeRow] {
		return t.Columns(
			tables.ImageColumn[*ThemeRow]("thumbnail").Label("Preview"),
			tables.TextColumn[*ThemeRow]("name").Label("Name").Sortable(),
			installedColumn(),
			tables.TextColumn[*ThemeRow]("state").Label("Status"),
		).Actions(append(o.rowActions(false), tables.EditAction[*ThemeRow](), tables.DeleteAction[*ThemeRow]())...)
	})

	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*ThemeRow, int, error) {
		tid, pid, _ := o.tenant(ctx)
		list, total, err := o.Engine.Store().ListThemes(ctx.GoContext(), tid, pid, themes.ThemeFilter{
			Scope: "mine", Search: search, Limit: perPage, Offset: (page - 1) * perPage,
		})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*ThemeRow, 0, len(list))
		for _, item := range list {
			rows = append(rows, toRow(item))
		}
		o.decorate(ctx, rows, true)
		return rows, total, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ThemeRow, error) {
		pid, err := parseID(id)
		if err != nil {
			return nil, err
		}
		th, err := o.Engine.Store().GetTheme(ctx.GoContext(), pid)
		if err != nil {
			return nil, err
		}
		row := toRow(*th)
		o.decorate(ctx, []*ThemeRow{row}, true)
		return row, nil
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		tid, pid, author := o.tenant(ctx)
		vis := themes.Visibility(str(data["visibility"]))
		if vis == "" {
			vis = themes.VisibilityPrivate
		}
		if vis != themes.VisibilityPublic && !o.Engine.CanUsePrivateThemes(ctx.GoContext()) {
			return fmt.Errorf("private themes need a plan that includes them")
		}
		var ownerT, ownerP *string
		if tid != "" {
			ownerT = &tid
		}
		if pid != "" {
			ownerP = &pid
		}
		_, err := o.Engine.Store().CreateTheme(ctx.GoContext(), themes.Theme{
			OwnerTenantID: ownerT, OwnerPartnerID: ownerP, AuthorName: author,
			Name: str(data["name"]), Slug: str(data["slug"]), Description: str(data["description"]),
			PreviewImageURL: str(data["preview_image_url"]),
			ContractVersion: o.Engine.Contract().Version, Visibility: vis, ModerationStatus: themes.ModerationDraft,
			IsPaidPrivate: vis != themes.VisibilityPublic, DraftVersion: 1,
		})
		return err
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		pid, err := parseID(id)
		if err != nil {
			return err
		}
		th, err := o.Engine.Store().GetTheme(ctx.GoContext(), pid)
		if err != nil {
			return err
		}
		if v := str(data["name"]); v != "" {
			th.Name = v
		}
		if v := str(data["slug"]); v != "" {
			th.Slug = v
		}
		if v, ok := data["description"].(string); ok {
			th.Description = v
		}
		if v, ok := data["preview_image_url"]; ok {
			th.PreviewImageURL = str(v)
		}
		if v := str(data["visibility"]); v != "" {
			vis := themes.Visibility(v)
			if vis != themes.VisibilityPublic && !o.Engine.CanUsePrivateThemes(ctx.GoContext()) {
				return fmt.Errorf("private themes need a plan that includes them")
			}
			th.Visibility, th.IsPaidPrivate = vis, vis != themes.VisibilityPublic
		}
		_, err = o.Engine.Store().UpdateTheme(ctx.GoContext(), *th)
		return err
	})
	res.OnDelete(func(ctx *filament.Context, id string) error {
		pid, err := parseID(id)
		if err != nil {
			return err
		}
		o.Engine.InvalidateTheme(pid)
		return o.Engine.Store().DeleteTheme(ctx.GoContext(), pid)
	})
	return res
}

// ThemeGallery shows the starter themes and approved library themes as
// image cards, with Preview, Use on storefront, Use default design and
// Copy to My Themes.
func ThemeGallery(o ResourceOptions) *filament.BaseResource[*ThemeRow] {
	res := filament.NewResource[*ThemeRow]("theme-gallery")
	res.ModelName("Theme").PluralModelName("Theme Gallery").
		NavigationGroup(o.Group).NavigationSort(o.SortBase+1).NavigationIcon("template").
		Pagination(24).PerPageOptions(12, 24, 48)
	res.ContentGrid(260)
	res.RecordID(func(r *ThemeRow) string { return strconv.FormatInt(r.ID, 10) })
	res.CanViewAny(func(ctx *filament.Context) bool { return o.can(ctx, "view") }).
		CanView(func(ctx *filament.Context, _ *ThemeRow) bool { return o.can(ctx, "view") }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *ThemeRow) bool { return false }).
		CanDelete(func(*filament.Context, *ThemeRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })

	res.Table(func(t *tables.Table[*ThemeRow]) *tables.Table[*ThemeRow] {
		return t.Columns(
			tables.ImageColumn[*ThemeRow]("thumbnail").Label("Preview"),
			tables.TextColumn[*ThemeRow]("name").Label("Theme").Sortable(),
			tables.TextColumn[*ThemeRow]("category").Label("For"),
			installedColumn(),
			tables.TextColumn[*ThemeRow]("description").Label("Description").Toggleable().ToggledHiddenByDefault(),
			tables.TextColumn[*ThemeRow]("author_name").Label("Author").Toggleable().ToggledHiddenByDefault(),
		).Actions(o.rowActions(true)...)
	})

	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*ThemeRow, int, error) {
		tid, pid, _ := o.tenant(ctx)
		list, total, err := o.Engine.Store().ListThemes(ctx.GoContext(), tid, pid, themes.ThemeFilter{
			Scope: "library", Search: search, Category: filters["category"], Limit: perPage, Offset: (page - 1) * perPage,
		})
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*ThemeRow, 0, len(list))
		for _, item := range list {
			rows = append(rows, toRow(item))
		}
		o.decorate(ctx, rows, false)
		return rows, total, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ThemeRow, error) {
		pid, err := parseID(id)
		if err != nil {
			return nil, err
		}
		th, err := o.Engine.Store().GetTheme(ctx.GoContext(), pid)
		if err != nil {
			return nil, err
		}
		row := toRow(*th)
		o.decorate(ctx, []*ThemeRow{row}, false)
		return row, nil
	})
	return res
}

// ThemeModeration lets platform operators approve or reject themes
// submitted to the public library.
func ThemeModeration(eng *themes.Engine, group string, sort int) *filament.BaseResource[*ThemeRow] {
	res := filament.NewResource[*ThemeRow]("theme-moderation")
	res.ModelName("Theme Review").PluralModelName("Theme Moderation").
		NavigationGroup(group).NavigationSort(sort).NavigationIcon("shield-check").
		Pagination(24).PerPageOptions(12, 24, 48)
	res.ContentGrid(260)
	res.RecordID(func(r *ThemeRow) string { return strconv.FormatInt(r.ID, 10) })
	ready := func() bool { return eng != nil && eng.Store() != nil }
	res.CanViewAny(func(*filament.Context) bool { return ready() }).
		CanView(func(*filament.Context, *ThemeRow) bool { return ready() }).
		CanEdit(func(*filament.Context, *ThemeRow) bool { return ready() }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *ThemeRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })

	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Moderation").Schema(
			forms.Select("moderation_status").Label("Decision").OptionList(
				forms.Option{Value: string(themes.ModerationApproved), Label: "Approve"},
				forms.Option{Value: string(themes.ModerationRejected), Label: "Reject"},
			).Required(),
			forms.Textarea("moderation_notes").Label("Notes").Rows(2),
		))
	})
	res.Table(func(t *tables.Table[*ThemeRow]) *tables.Table[*ThemeRow] {
		return t.Columns(
			tables.ImageColumn[*ThemeRow]("thumbnail").Label("Preview"),
			tables.TextColumn[*ThemeRow]("name").Label("Theme"),
			tables.TextColumn[*ThemeRow]("author_name").Label("Author"),
			tables.TextColumn[*ThemeRow]("moderation_status").Label("Status"),
		).Actions(tables.EditAction[*ThemeRow]())
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*ThemeRow, int, error) {
		list, total, err := eng.Store().ListThemes(ctx.GoContext(), "", "", themes.ThemeFilter{
			Scope: "moderation", Search: search, Limit: perPage, Offset: (page - 1) * perPage,
		})
		if err != nil {
			return nil, 0, err
		}
		var o ResourceOptions
		rows := make([]*ThemeRow, 0, len(list))
		for _, item := range list {
			row := toRow(item)
			row.Thumbnail = o.thumbnail(row.PreviewImageURL, o.base(ctx))
			rows = append(rows, row)
		}
		return rows, total, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ThemeRow, error) {
		pid, err := parseID(id)
		if err != nil {
			return nil, err
		}
		th, err := eng.Store().GetTheme(ctx.GoContext(), pid)
		if err != nil {
			return nil, err
		}
		return toRow(*th), nil
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		pid, err := parseID(id)
		if err != nil {
			return err
		}
		_, err = eng.Store().ModerateTheme(ctx.GoContext(), pid, themes.ModerationStatus(str(data["moderation_status"])), str(data["moderation_notes"]))
		return err
	})
	return res
}
