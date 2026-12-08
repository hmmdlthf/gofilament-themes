package studio

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// ContextResolver extracts the authenticated tenant ID, partner ID, and display name
// from the incoming admin HTTP request.
type ContextResolver func(r *http.Request) (tenantID, partnerID, authorName, basePreviewURL string, ok bool)

// Handler exposes framework-agnostic HTTP/JSON endpoints for Prompt Studio,
// slot validation/editing, .zip import/export, preview URL signing, fork, publish, and install.
type Handler struct {
	Engine  *themes.Engine
	Resolve ContextResolver
}

// NewHandler creates a studio HTTP handler.
func NewHandler(engine *themes.Engine, resolve ContextResolver) *Handler {
	return &Handler{Engine: engine, Resolve: resolve}
}

// HandlePrompt handles GET ?vibe=...&slots=landing,pdp&notes=...
func (h *Handler) HandlePrompt(w http.ResponseWriter, r *http.Request) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var brand themes.BrandContext
	if h.Engine.Contract().AppName != "" {
		brand.BrandName = h.Engine.Contract().AppName
	}
	var slots []string
	if raw := strings.TrimSpace(r.URL.Query().Get("slots")); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if s := strings.TrimSpace(p); s != "" {
				slots = append(slots, s)
			}
		}
	}
	prompt := themes.BuildMasterPrompt(h.Engine.Contract(), themes.PromptOptions{
		Vibe:       strings.TrimSpace(r.URL.Query().Get("vibe")),
		SlotNames:  slots,
		Brand:      brand,
		ExtraNotes: strings.TrimSpace(r.URL.Query().Get("notes")),
	})
	doc := themes.BuildContractDoc(h.Engine.Contract())
	writeJSON(w, http.StatusOK, map[string]any{
		"prompt":   prompt,
		"contract": doc,
	})
}

// HandleUpsertSlot validates and saves a slot template on the theme's DraftVersion.
func (h *Handler) HandleUpsertSlot(w http.ResponseWriter, r *http.Request, themeID int64, slotName string) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		HTMLContent string `json:"html_content"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	th, err := h.Engine.Store().GetTheme(r.Context(), themeID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "theme not found"})
		return
	}
	if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	val := h.Engine.Validate(slotName, req.HTMLContent, th.Visibility)
	ver := th.DraftVersion
	if ver <= 0 {
		ver = 1
	}
	tpl, err := h.Engine.Store().UpsertSlotTemplate(r.Context(), themes.ThemeTemplate{
		ThemeID:          th.ID,
		Version:          ver,
		SlotName:         slotName,
		HTMLContent:      req.HTMLContent,
		ValidationPassed: val.Passed,
		ValidationErrors: val.Errors,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	h.Engine.InvalidateTheme(th.ID)
	status := http.StatusOK
	if !val.Passed {
		status = http.StatusUnprocessableEntity
	}
	writeJSON(w, status, map[string]any{
		"validation": val,
		"template":   tpl,
	})
}

// HandleImportZip imports a .zip archive of <slot>.html files into the theme's DraftVersion.
func (h *Handler) HandleImportZip(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	th, err := h.Engine.Store().GetTheme(r.Context(), themeID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "theme not found"})
		return
	}
	if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 5*1024*1024+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	res, err := themes.ImportZip(r.Context(), h.Engine, themeID, body)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// HandleExportZip exports a theme's slots as a .zip download.
func (h *Handler) HandleExportZip(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	data, err := themes.ExportZip(r.Context(), h.Engine, themeID, 0)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="theme-`+strconv.FormatInt(themeID, 10)+`.zip"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// HandlePreviewURL generates a short-lived HMAC-signed preview URL.
func (h *Handler) HandlePreviewURL(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, baseURL, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if _, err := h.Engine.Store().GetTheme(r.Context(), themeID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "theme not found"})
		return
	}
	url := themes.SignPreviewURL(baseURL+"/", themeID, tenantID, 30*time.Minute, h.Engine.PreviewSecret())
	writeJSON(w, http.StatusOK, map[string]any{"preview_url": url})
}

// HandlePublish bumps ActiveVersion to DraftVersion and optionally activates for the tenant.
func (h *Handler) HandlePublish(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		Activate     bool `json:"activate"`
		SubmitPublic bool `json:"submit_public"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)

	th, err := h.Engine.Store().GetTheme(r.Context(), themeID)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "theme not found"})
		return
	}
	if th.OwnerTenantID == nil || *th.OwnerTenantID != tenantID {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
		return
	}
	pub, err := h.Engine.Store().PublishTheme(r.Context(), themeID, req.SubmitPublic)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if req.Activate {
		_ = h.Engine.Store().SetInstall(r.Context(), themes.ThemeInstall{
			TenantID:      tenantID,
			ThemeID:       pub.ID,
			PinnedVersion: pub.ActiveVersion,
		})
	}
	h.Engine.InvalidateTheme(pub.ID)
	writeJSON(w, http.StatusOK, map[string]any{"theme": pub})
}

// HandleInstall makes a theme the current tenant's storefront theme
// (body {"apply_defaults": true} also applies its default sections).
func (h *Handler) HandleInstall(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		ApplyDefaults bool `json:"apply_defaults"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	th, err := h.Engine.Install(r.Context(), tenantID, themeID, themes.InstallOptions{ApplyDefaults: req.ApplyDefaults})
	if err != nil {
		if th == nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"installed": true, "theme_id": th.ID, "warning": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"installed": true, "theme_id": th.ID, "version": th.ActiveVersion})
}

// HandleUninstall clears the current tenant's installed theme, so every
// slot renders the host's default templates again. The theme itself is kept.
func (h *Handler) HandleUninstall(w http.ResponseWriter, r *http.Request) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if err := h.Engine.Uninstall(r.Context(), tenantID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"installed": false})
}

// HandleCheck re-validates a theme against the current contract
// (GET, optional ?version=N).
func (h *Handler) HandleCheck(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, _, _, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	ver, _ := strconv.Atoi(r.URL.Query().Get("version"))
	chk, err := h.Engine.CheckTheme(r.Context(), themeID, ver)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "theme not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"check": chk, "summary": chk.Summary()})
}

// HandleFork forks an existing theme into the current tenant's workspace.
func (h *Handler) HandleFork(w http.ResponseWriter, r *http.Request, themeID int64) {
	tenantID, partnerID, author, _, ok := h.resolve(r)
	if !ok || tenantID == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	var req struct {
		Name       string            `json:"name"`
		Visibility themes.Visibility `json:"visibility"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req)
	vis := req.Visibility
	if vis == "" {
		vis = themes.VisibilityPrivate
	}
	if vis != themes.VisibilityPublic && !h.Engine.CanUsePrivateThemes(r.Context()) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "private themes require an active plan entitlement"})
		return
	}
	forked, err := h.Engine.Store().ForkTheme(r.Context(), themeID, tenantID, partnerID, author, req.Name, vis)
	if err != nil {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"theme": forked})
}

func (h *Handler) resolve(r *http.Request) (string, string, string, string, bool) {
	if h.Resolve == nil {
		return "", "", "", "", false
	}
	return h.Resolve(r)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

var _ = context.Background
