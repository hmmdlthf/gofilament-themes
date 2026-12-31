package themes

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/mcp"
)

// MCPOptions configures the theme tools an AI connector offers (see
// MCPProvider). The connector itself (sign-in, tokens, transport) is the
// host app's: golaravel pkg/mcp and gofilament Panel.MCP.
type MCPOptions struct {
	Engine *Engine
	// Scope returns the workspace (tenant) and, for partner themes, the
	// partner the call works for. ok false hides the tools (no workspace).
	// Default: the caller's TenantID.
	Scope func(ctx context.Context, c *mcp.Caller) (tenantID, partnerID string, ok bool)
	// Allow gates the tools (e.g. the e-commerce add-on); nil allows them.
	Allow func(ctx context.Context, c *mcp.Caller) bool
	// PreviewBase is the storefront origin preview links are signed for.
	PreviewBase func(ctx context.Context, tenantID string) string
	// Branding is the workspace's brand for themes://brand.
	Branding func(ctx context.Context, tenantID string) Branding
	// Author names new themes' author; default the user's name, else "AI author".
	Author func(ctx context.Context, c *mcp.Caller) string
	// PreviewTTL of preview links; default 30 minutes.
	PreviewTTL time.Duration
}

type mcpProvider struct{ o MCPOptions }

// MCPProvider returns the theme tools for an AI connector:
//
//	themes_list         read   the workspace's themes, or the public library
//	themes_create       write  a new draft theme (or a fork)
//	themes_upsert_slot  write  save and validate one slot of a draft
//	themes_save_style   write  a theme's CSS variables and extra CSS
//	themes_preview_url  read   a signed preview link
//	themes_publish      write  publish the draft; activate makes it live (destructive)
//
// and the resources themes://contract and themes://brand.
func MCPProvider(o MCPOptions) mcp.Provider {
	if o.Engine == nil {
		panic("themes: MCPOptions.Engine is required")
	}
	if o.PreviewTTL <= 0 {
		o.PreviewTTL = 30 * time.Minute
	}
	return &mcpProvider{o: o}
}

func (p *mcpProvider) scope(ctx context.Context, c *mcp.Caller) (string, string, bool) {
	if p.o.Scope != nil {
		return p.o.Scope(ctx, c)
	}
	return c.TenantID, "", c.TenantID != ""
}

func (p *mcpProvider) allow(ctx context.Context, c *mcp.Caller) bool {
	if _, _, ok := p.scope(ctx, c); !ok {
		return false
	}
	return p.o.Allow == nil || p.o.Allow(ctx, c)
}

func (p *mcpProvider) author(ctx context.Context, c *mcp.Caller) string {
	if p.o.Author != nil {
		if a := strings.TrimSpace(p.o.Author(ctx, c)); a != "" {
			return a
		}
	}
	if n, ok := c.User.(interface{ GetName() string }); ok && strings.TrimSpace(n.GetName()) != "" {
		return n.GetName()
	}
	return "AI author"
}

func (p *mcpProvider) slotNames() []string {
	var names []string
	for _, sl := range p.o.Engine.Contract().Slots {
		names = append(names, sl.Name)
	}
	return names
}

func (p *mcpProvider) MCPResources() []mcp.Resource {
	return []mcp.Resource{
		{URI: "themes://contract", Name: "Theme contract", MimeType: "application/json",
			Description: "Slots, required hooks and mock data every theme must follow.",
			Allow:       p.allow,
			Read: func(ctx context.Context, c *mcp.Caller) (string, error) {
				raw, err := ContractSchemaJSON(p.o.Engine.Contract())
				return string(raw), err
			}},
		{URI: "themes://brand", Name: "Store brand", MimeType: "application/json",
			Description: "The workspace's name, logo, colours and currency to design for.",
			Allow:       p.allow,
			Read: func(ctx context.Context, c *mcp.Caller) (string, error) {
				tid, _, _ := p.scope(ctx, c)
				var b Branding
				if p.o.Branding != nil {
					b = p.o.Branding(ctx, tid)
				}
				raw, _ := json.MarshalIndent(BrandContext{BrandName: b.Name, LogoURL: b.LogoURL, PrimaryColor: b.PrimaryColor,
					AccentColor: b.AccentColor, Currency: b.Currency}, "", "  ")
				return string(raw), nil
			}},
	}
}

func (p *mcpProvider) MCPTools() []mcp.Tool {
	themeID := mcp.Integer("Theme id (from themes_create or themes_list)")
	slot := mcp.String("Storefront slot name from themes://contract")
	if names := p.slotNames(); len(names) > 0 {
		slot["enum"] = names
	}
	return append([]mcp.Tool{
		{
			Name: "themes_list", Title: "List themes",
			Description: "List this store's own themes (scope \"mine\") or approved library themes (scope \"library\"). Changes nothing.",
			Annotations: mcp.Annotations{ReadOnly: true},
			Input:       mcp.Object(map[string]mcp.Schema{"scope": mcp.Enum("mine (default) or library", "mine", "library")}),
			Allow:       p.allow,
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, pid, _ := p.scope(ctx, c)
				scope := a.String("scope")
				if scope == "" {
					scope = "mine"
				}
				list, total, err := p.o.Engine.Store().ListThemes(ctx, tid, pid, ThemeFilter{Scope: scope, Limit: 50})
				if err != nil {
					return mcp.Result{}, err
				}
				if scope != "mine" {
					return mcp.JSON(map[string]any{"items": list, "total": total}), nil
				}
				// Own themes carry a compatibility check against the current
				// storefront, so an AI sees themes that need fixing.
				items := make([]map[string]any, 0, len(list))
				for _, th := range list {
					raw, _ := json.Marshal(th)
					var m map[string]any
					_ = json.Unmarshal(raw, &m)
					if chk, err := p.o.Engine.CheckTheme(ctx, th.ID, 0); err == nil {
						m["compatibility"] = chk.Summary()
						if !chk.OK {
							m["compatibility_details"] = chk.Slots
						}
					}
					items = append(items, m)
				}
				return mcp.JSON(map[string]any{"items": items, "total": total}), nil
			},
		},
		{
			Name: "themes_create", Title: "Create theme",
			Description: "Create a new draft theme, or fork an existing one with fork_from_id. Nothing changes on the live store.",
			Input: mcp.Object(map[string]mcp.Schema{
				"name":         mcp.String("Theme name"),
				"description":  mcp.String(""),
				"visibility":   mcp.Enum("public (default); private and partner need a plan entitlement", "public", "private", "partner"),
				"fork_from_id": mcp.Integer("Theme id to fork instead of starting empty"),
			}, "name"),
			Allow:   p.allow,
			Summary: func(a mcp.Args) string { return "Create draft theme '" + a.String("name") + "'" },
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, pid, _ := p.scope(ctx, c)
				name := a.String("name")
				if name == "" {
					return mcp.Error("name is required"), nil
				}
				vis := Visibility(a.String("visibility"))
				if vis == "" {
					vis = VisibilityPublic
				}
				if vis != VisibilityPublic && !p.o.Engine.CanUsePrivateThemes(ctx) {
					return mcp.Error("private themes need a plan entitlement", "use visibility \"public\""), nil
				}
				author := p.author(ctx, c)
				if fork, ok := a.Int64("fork_from_id"); ok && fork > 0 {
					th, err := p.o.Engine.Store().ForkTheme(ctx, fork, tid, pid, author, name, vis)
					if err != nil {
						return mcp.Result{}, err
					}
					return mcp.JSON(map[string]any{"theme": th}), nil
				}
				var owner *string
				if pid != "" {
					owner = &pid
				}
				th, err := p.o.Engine.Store().CreateTheme(ctx, Theme{
					OwnerTenantID: &tid, OwnerPartnerID: owner, AuthorName: author, Name: name,
					Description: a.String("description"), ContractVersion: p.o.Engine.Contract().Version,
					Visibility: vis, ModerationStatus: ModerationDraft, IsPaidPrivate: vis != VisibilityPublic, DraftVersion: 1,
				})
				if err != nil {
					return mcp.Result{}, err
				}
				return mcp.JSON(map[string]any{"theme": th, "next": "call themes_upsert_slot for each slot in themes://contract"}), nil
			},
		},
		{
			Name: "themes_upsert_slot", Title: "Save slot template",
			Description: "Save the HTML template for one slot of a draft theme and validate it against the contract. Only the draft changes, never the live store. isError is true with the validation errors when it fails; fix them and call again with the full template.",
			Annotations: mcp.Annotations{Idempotent: true},
			Input: mcp.Object(map[string]mcp.Schema{
				"theme_id":     themeID,
				"slot_name":    slot,
				"html_content": mcp.String("Go html/template source for the slot; keep the slot's required hooks"),
			}, "theme_id", "slot_name", "html_content"),
			Allow: p.allow,
			Summary: func(a mcp.Args) string {
				return fmt.Sprintf("Save slot %s of theme %s", a.String("slot_name"), a.String("theme_id"))
			},
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				id, _ := a.Int64("theme_id")
				slotName := a.String("slot_name")
				html, _ := a["html_content"].(string)
				if id <= 0 {
					return mcp.Error("theme_id is required (from themes_create or themes_list)"), nil
				}
				if _, ok := p.o.Engine.Contract().Slot(slotName); !ok {
					return mcp.Error(fmt.Sprintf("unknown slot_name %q", slotName), "valid slots: "+strings.Join(p.slotNames(), ", ")), nil
				}
				th, err := p.o.Engine.Store().GetTheme(ctx, id)
				if err != nil {
					return mcp.Error(fmt.Sprintf("theme %d not found", id)), nil
				}
				if th.OwnerTenantID == nil || *th.OwnerTenantID != tid {
					return mcp.Error(fmt.Sprintf("theme %d belongs to another store", id), "create your own with themes_create, or fork it"), nil
				}
				val := p.o.Engine.Validate(slotName, html, th.Visibility)
				if ctx.Err() != nil {
					return mcp.Error("validation did not finish in time"), nil
				}
				ver := th.DraftVersion
				if ver <= 0 {
					ver = 1
				}
				tpl, err := p.o.Engine.Store().UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: ver, SlotName: slotName,
					HTMLContent: html, ValidationPassed: val.Passed, ValidationErrors: val.Errors})
				if err != nil {
					return mcp.Result{}, fmt.Errorf("saving the slot failed: %w", err)
				}
				p.o.Engine.InvalidateTheme(th.ID)
				out := map[string]any{"theme_id": th.ID, "slot_name": slotName, "version": ver, "template_id": tpl.ID,
					"bytes": len(html), "validation_passed": val.Passed}
				if len(val.Errors) > 0 {
					out["errors"] = val.Errors
				}
				if len(val.Warnings) > 0 {
					out["warnings"] = val.Warnings
				}
				if val.Passed {
					out["next"] = "slot saved; upsert the remaining slots, then themes_preview_url"
				} else {
					out["next"] = "saved as a draft but it failed validation; fix every error and call themes_upsert_slot again with the full template"
				}
				res := mcp.JSON(out)
				res.IsError = !val.Passed
				return res, nil
			},
		},
		{
			Name: "themes_save_style", Title: "Save theme style",
			Description: "Give one of this store's own themes its colours, fonts and extra CSS for the default pages (shop, product, cart, policies), without replacing their templates. " +
				"Replaces the theme's whole style: send every variable and all the CSS. Style is not versioned: if the theme is in use, the live store changes at once; " +
				"to try it first, save it on another theme and open themes_preview_url. Load fonts with @font-face (no @import).",
			Annotations: mcp.Annotations{Idempotent: true},
			Input: mcp.Object(map[string]mcp.Schema{
				"theme_id": themeID,
				"css_vars": {"type": "object", "description": "CSS variables for :root by name, e.g. {\"--accent\": \"#0f766e\"}", "additionalProperties": map[string]any{"type": "string"}},
				"css":      mcp.String("Extra stylesheet text, after the store's own; dark mode and media queries go here"),
			}, "theme_id"),
			Allow:   p.allow,
			Summary: func(a mcp.Args) string { return "Replace the style of theme " + a.String("theme_id") },
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				id, _ := a.Int64("theme_id")
				th, err := p.o.Engine.Store().GetTheme(ctx, id)
				if err != nil {
					return mcp.Error(fmt.Sprintf("theme %d not found", id)), nil
				}
				if th.OwnerTenantID == nil || *th.OwnerTenantID != tid {
					return mcp.Error(fmt.Sprintf("theme %d belongs to another store", id), "create your own with themes_create, or fork it"), nil
				}
				var in struct {
					Vars map[string]string `json:"css_vars"`
					CSS  string            `json:"css"`
				}
				if err := a.Decode(&in); err != nil {
					return mcp.Error("css_vars must be an object of text values and css must be text: " + err.Error()), nil
				}
				if in.Vars == nil && in.CSS == "" {
					return mcp.Error("send css_vars, css or both", "css_vars {} clears the style"), nil
				}
				if errs := CheckStyle(in.Vars, in.CSS); len(errs) > 0 {
					res := mcp.JSON(map[string]any{"saved": false, "errors": errs})
					res.IsError = true
					return res, nil
				}
				_, live, err := p.o.Engine.SaveStyle(ctx, tid, id, in.Vars, in.CSS)
				if err != nil {
					return mcp.Result{}, fmt.Errorf("saving the style failed: %w", err)
				}
				next := "check it with themes_preview_url"
				if live {
					next = "the live store shows it now"
				}
				return mcp.JSON(map[string]any{"saved": true, "theme_id": id, "live": live, "next": next}), nil
			},
		},
		{
			Name: "themes_preview_url", Title: "Preview theme",
			Description: "Get a signed preview link for the draft theme (valid 30 minutes). Changes nothing.",
			Annotations: mcp.Annotations{ReadOnly: true},
			Input:       mcp.Object(map[string]mcp.Schema{"theme_id": themeID}, "theme_id"),
			Allow:       p.allow,
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				id, _ := a.Int64("theme_id")
				th, err := p.o.Engine.Store().GetTheme(ctx, id)
				if err != nil || th.OwnerTenantID == nil || *th.OwnerTenantID != tid {
					return mcp.Error(fmt.Sprintf("theme %d not found", id)), nil
				}
				base := ""
				if p.o.PreviewBase != nil {
					base = p.o.PreviewBase(ctx, tid)
				}
				u := SignPreviewURL(base+"/", id, tid, p.o.PreviewTTL, p.o.Engine.PreviewSecret())
				return mcp.JSON(map[string]any{"preview_url": u, "expires_in_minutes": int(p.o.PreviewTTL.Minutes())}), nil
			},
		},
		{
			Name: "themes_publish", Title: "Publish theme",
			Description: "Publish the draft version. activate installs it on this store so customers see it; submit_public sends it to moderation for the public library.",
			Annotations: mcp.Annotations{Destructive: true, Idempotent: true},
			Input: mcp.Object(map[string]mcp.Schema{
				"theme_id":      themeID,
				"activate":      mcp.Boolean("Make it the live storefront theme"),
				"submit_public": mcp.Boolean("Submit it to the public library (moderated)"),
			}, "theme_id"),
			Allow: p.allow,
			Summary: func(a mcp.Args) string {
				s := "Publish theme " + a.String("theme_id")
				if a.Bool("activate") {
					s += " and make it live on the store"
				}
				if a.Bool("submit_public") {
					s += " and submit it to the public library"
				}
				return s
			},
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				id, _ := a.Int64("theme_id")
				th, err := p.o.Engine.Store().GetTheme(ctx, id)
				if err != nil {
					return mcp.Error(fmt.Sprintf("theme %d not found", id)), nil
				}
				if th.OwnerTenantID == nil || *th.OwnerTenantID != tid {
					return mcp.Error(fmt.Sprintf("theme %d belongs to another store", id)), nil
				}
				pub, err := p.o.Engine.Store().PublishTheme(ctx, id, a.Bool("submit_public"))
				if err != nil {
					return mcp.Result{}, err
				}
				activate := a.Bool("activate")
				if activate {
					if err := p.o.Engine.Store().SetInstall(ctx, ThemeInstall{TenantID: tid, ThemeID: pub.ID, PinnedVersion: pub.ActiveVersion}); err != nil {
						return mcp.Error("published, but activating failed: " + err.Error()), nil
					}
				}
				p.o.Engine.InvalidateTheme(pub.ID)
				return mcp.JSON(map[string]any{"theme": pub, "activated": activate}), nil
			},
		},
		{
			Name: "themes_install", Title: "Use theme on the store",
			Description: "Make a published theme (your own or one from the library, such as a starter theme) the live store's design. " +
				"apply_sections true also replaces the page sections with the theme's suggested ones. Changes the live store at once.",
			Input: mcp.Object(map[string]mcp.Schema{
				"theme_id":       themeID,
				"apply_sections": mcp.Boolean("Also use the theme's suggested page sections (replaces the current ones)"),
			}, "theme_id"),
			Allow: p.allow,
			Summary: func(a mcp.Args) string {
				s := "Make theme " + a.String("theme_id") + " the live store's design"
				if a.Bool("apply_sections") {
					s += " and replace the page sections with its suggested ones"
				}
				return s
			},
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				id, _ := a.Int64("theme_id")
				if id <= 0 {
					return mcp.Error("theme_id is required (from themes_list)"), nil
				}
				th, err := p.o.Engine.Install(ctx, tid, id, InstallOptions{ApplyDefaults: a.Bool("apply_sections")})
				if err != nil && th == nil {
					return mcp.Error(err.Error(), "list installable themes with themes_list scope library or mine"), nil
				}
				out := map[string]any{"installed": true, "theme_id": th.ID, "name": th.Name}
				if err != nil {
					out["warning"] = err.Error()
				}
				return mcp.JSON(out), nil
			},
		},
		{
			Name: "themes_uninstall", Title: "Use the default design",
			Description: "Stop using the installed theme: the live store shows the default design again. The theme itself is kept.",
			Annotations: mcp.Annotations{Idempotent: true},
			Input:       mcp.Object(map[string]mcp.Schema{}),
			Allow:       p.allow,
			Summary:     func(mcp.Args) string { return "Switch the live store back to the default design" },
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				if err := p.o.Engine.Uninstall(ctx, tid); err != nil {
					return mcp.Result{}, err
				}
				return mcp.JSON(map[string]any{"installed": false}), nil
			},
		},
	}, p.sectionTools()...)
}

// sectionTools read and change the workspace's sections (hero, product
// rows…) when the host stores them (Config.Sections).
func (p *mcpProvider) sectionTools() []mcp.Tool {
	eng := p.o.Engine
	slots := eng.SectionSlots()
	if eng.Sections() == nil || len(slots) == 0 {
		return nil
	}
	slot := mcp.String("Slot whose sections to use (default " + slots[0] + ")")
	slot["enum"] = slots
	pick := func(a mcp.Args) (SlotSpec, bool) {
		name := a.String("slot_name")
		if name == "" {
			name = slots[0]
		}
		sp, ok := eng.Contract().Slot(name)
		return sp, ok && len(sp.SectionSpecs) > 0
	}
	sectionItem := mcp.Object(map[string]mcp.Schema{
		"id":       mcp.String("Keep the id of an existing section; leave empty for a new one"),
		"type":     mcp.String("Section type from available_types"),
		"enabled":  mcp.Boolean("Shown on the page"),
		"settings": {"type": "object", "description": "Settings by key, as listed for the type"},
	}, "type", "enabled")
	return []mcp.Tool{
		{
			Name: "themes_sections_get", Title: "Get page sections",
			Description: "The sections this store shows on a page (for example the homepage), in order, with their settings, plus every section type and its settings. Changes nothing.",
			Annotations: mcp.Annotations{ReadOnly: true},
			Input:       mcp.Object(map[string]mcp.Schema{"slot_name": slot}),
			Allow:       p.allow,
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				sp, ok := pick(a)
				if !ok {
					return mcp.Error("this page has no sections", "valid slots: "+strings.Join(slots, ", ")), nil
				}
				secs, err := eng.Sections().GetSections(ctx, tid, sp.Name)
				if err != nil {
					return mcp.Result{}, err
				}
				return mcp.JSON(map[string]any{"slot_name": sp.Name, "sections": secs, "available_types": sp.SectionSpecs}), nil
			},
		},
		{
			Name: "themes_sections_save", Title: "Save page sections",
			Description: "Replace the sections of a page with this ordered list. This changes the live store at once (not a theme draft). " +
				"Send the full list: sections left out are removed. Keep each existing section's id. isError is true with the problems when the list is invalid; nothing is saved then.",
			Annotations: mcp.Annotations{Idempotent: true},
			Input: mcp.Object(map[string]mcp.Schema{
				"slot_name": slot,
				"sections":  {"type": "array", "description": "Sections in page order", "items": sectionItem},
			}, "sections"),
			Allow: p.allow,
			Summary: func(a mcp.Args) string {
				n := 0
				if list, ok := a["sections"].([]any); ok {
					n = len(list)
				}
				name := a.String("slot_name")
				if name == "" {
					name = slots[0]
				}
				return fmt.Sprintf("Replace the %s page's sections with %d section(s) on the live store", name, n)
			},
			Handle: func(ctx context.Context, c *mcp.Caller, a mcp.Args) (mcp.Result, error) {
				tid, _, _ := p.scope(ctx, c)
				sp, ok := pick(a)
				if !ok {
					return mcp.Error("this page has no sections", "valid slots: "+strings.Join(slots, ", ")), nil
				}
				var in struct {
					Sections []SectionInstance `json:"sections"`
				}
				if err := a.Decode(&in); err != nil {
					return mcp.Error("sections must be a list of {id, type, enabled, settings}: " + err.Error()), nil
				}
				saved, errs, err := eng.SaveSections(ctx, tid, sp.Name, in.Sections)
				if err != nil {
					return mcp.Result{}, err
				}
				if len(errs) > 0 {
					res := mcp.JSON(map[string]any{"saved": false, "errors": errs})
					res.IsError = true
					return res, nil
				}
				return mcp.JSON(map[string]any{"saved": true, "sections": saved,
					"next": "check the page with themes_preview_url or the live store"}), nil
			},
		},
	}
}
