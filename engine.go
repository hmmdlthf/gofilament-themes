package themes

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/http"
	"sync"
)

type cacheKey struct {
	themeID  int64
	version  int
	slotName string
	funcsKey string
}

type cacheEntry struct {
	key cacheKey
	tpl *template.Template
}

// Engine compiles, caches, validates, and renders contract-driven storefront templates
// with automatic per-slot fallback to the host application's DefaultFS.
type Engine struct {
	cfg      Config
	mu       sync.Mutex
	cap      int
	ll       *list.List
	items    map[cacheKey]*list.Element
	defaults map[string]*template.Template
	// defaultSrc keeps each default slot's source, to parse it again with
	// per-render funcs (an executed template can't be cloned).
	defaultSrc map[string]string
}

// NewEngine creates a theme Engine and pre-parses all DefaultFS fallback slots.
func NewEngine(cfg Config) *Engine {
	capN := cfg.CacheCapacity
	if capN <= 0 {
		capN = 256
	}
	e := &Engine{
		cfg:        cfg,
		cap:        capN,
		ll:         list.New(),
		items:      make(map[cacheKey]*list.Element, capN),
		defaults:   make(map[string]*template.Template, len(cfg.Contract.DefaultMap)),
		defaultSrc: make(map[string]string, len(cfg.Contract.DefaultMap)),
	}
	for slotName, path := range cfg.Contract.DefaultMap {
		if cfg.Contract.DefaultFS == nil {
			continue
		}
		raw, err := fs.ReadFile(cfg.Contract.DefaultFS, path)
		if err != nil {
			continue
		}
		t := template.New(slotName).Funcs(withSectionStub(cfg.Contract.FuncMap))
		if parsed, err := t.Parse(string(raw)); err == nil {
			bindSections(parsed, nil)
			e.defaults[slotName] = parsed
			e.defaultSrc[slotName] = string(raw)
		}
	}
	return e
}

// Contract returns the host application's template contract.
func (e *Engine) Contract() Contract { return e.cfg.Contract }

// Store returns the configured ThemeStore.
func (e *Engine) Store() ThemeStore { return e.cfg.Store }

// PreviewSecret returns the HMAC secret used for signed preview URLs.
func (e *Engine) PreviewSecret() string { return e.cfg.PreviewSecret }

// CanUsePrivateThemes checks whether the current context is entitled to private/partner themes.
func (e *Engine) CanUsePrivateThemes(ctx context.Context) bool {
	if e.cfg.PrivateGate == nil {
		return true
	}
	return e.cfg.PrivateGate(ctx)
}

// Validate runs the 4-stage validation pipeline for a slot against the contract.
func (e *Engine) Validate(slotName, htmlContent string, visibility Visibility) ValidationResult {
	spec, ok := e.cfg.Contract.Slot(slotName)
	if !ok {
		return ValidationResult{
			Passed: false,
			Errors: []string{fmt.Sprintf("unknown slot %q", slotName)},
		}
	}
	return validateSlot(spec, e.cfg.Contract.FuncMap, htmlContent, visibility, e.cfg.AllowedScriptHosts, e.defaults[slotName])
}

// InvalidateTheme evicts all cached compiled templates belonging to themeID.
func (e *Engine) InvalidateTheme(themeID int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, el := range e.items {
		if k.themeID == themeID {
			e.ll.Remove(el)
			delete(e.items, k)
		}
	}
}

// RenderHTTP resolves any signed preview query param or active tenant theme, renders
// the slot into a buffer, and writes the response with text/html; charset=utf-8.
func (e *Engine) RenderHTTP(w http.ResponseWriter, r *http.Request, tenantID, slotName string, data any) error {
	var previewThemeID int64
	if id, ok := VerifyPreviewRequest(r, tenantID, e.cfg.PreviewSecret); ok {
		previewThemeID = id
	}
	buf, err := e.RenderToBuffer(r.Context(), tenantID, previewThemeID, slotName, data)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(buf)
	return err
}

// Render resolves and writes the rendered HTML for slotName directly into w.
func (e *Engine) Render(ctx context.Context, w io.Writer, tenantID string, previewThemeID int64, slotName string, data any) error {
	buf, err := e.RenderToBuffer(ctx, tenantID, previewThemeID, slotName, data)
	if err != nil {
		return err
	}
	_, err = w.Write(buf)
	return err
}

// RenderToBuffer resolves the custom (or preview) template for slotName, executes it,
// and falls back transparently to DefaultFS if the slot is missing or errors at runtime.
func (e *Engine) RenderToBuffer(ctx context.Context, tenantID string, previewThemeID int64, slotName string, data any) ([]byte, error) {
	rf := renderFuncsFrom(ctx)
	if custom := e.resolveCustomTemplate(ctx, tenantID, previewThemeID, slotName, rf); custom != nil {
		var buf bytes.Buffer
		if err := custom.Execute(&buf, data); err == nil {
			return buf.Bytes(), nil
		}
	}
	def := e.defaultFor(slotName, rf)
	if def == nil {
		return nil, fmt.Errorf("themes: no template available for slot %q", slotName)
	}
	var buf bytes.Buffer
	if err := def.Execute(&buf, data); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (e *Engine) resolveCustomTemplate(ctx context.Context, tenantID string, previewThemeID int64, slotName string, rf RenderFuncs) *template.Template {
	if e.cfg.Store == nil {
		return nil
	}
	var themeID int64
	var version int

	if previewThemeID > 0 {
		th, err := e.cfg.Store.GetTheme(ctx, previewThemeID)
		if err != nil || th == nil {
			return nil
		}
		themeID = th.ID
		version = th.DraftVersion
		if version <= 0 {
			version = th.ActiveVersion
		}
	} else if tenantID != "" {
		inst, err := e.cfg.Store.GetInstall(ctx, tenantID)
		if err != nil || inst == nil || inst.ThemeID <= 0 {
			return nil
		}
		themeID = inst.ThemeID
		version = inst.PinnedVersion
		if version <= 0 {
			if th, err := e.cfg.Store.GetTheme(ctx, themeID); err == nil && th != nil {
				version = th.ActiveVersion
			}
		}
	}

	if themeID <= 0 || version <= 0 {
		return nil
	}

	key := cacheKey{themeID: themeID, version: version, slotName: slotName, funcsKey: rf.Key}
	if cached := e.getCache(key); cached != nil {
		return cached
	}

	tplRow, err := e.cfg.Store.GetSlotTemplate(ctx, themeID, version, slotName)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return nil
		}
		return nil
	}
	if !tplRow.ValidationPassed {
		return nil
	}
	parsed, err := template.New(slotName).Funcs(e.funcsFor(rf)).Parse(tplRow.HTMLContent)
	if err != nil {
		return nil
	}
	bindSections(parsed, e.defaultFor(slotName, rf))
	e.putCache(key, parsed)
	return parsed
}

func (e *Engine) getCache(k cacheKey) *template.Template {
	e.mu.Lock()
	defer e.mu.Unlock()
	if el, ok := e.items[k]; ok {
		e.ll.MoveToFront(el)
		return el.Value.(*cacheEntry).tpl
	}
	return nil
}

func (e *Engine) putCache(k cacheKey, tpl *template.Template) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if el, ok := e.items[k]; ok {
		el.Value.(*cacheEntry).tpl = tpl
		e.ll.MoveToFront(el)
		return
	}
	el := e.ll.PushFront(&cacheEntry{key: k, tpl: tpl})
	e.items[k] = el
	if e.ll.Len() > e.cap {
		oldest := e.ll.Back()
		if oldest != nil {
			e.ll.Remove(oldest)
			delete(e.items, oldest.Value.(*cacheEntry).key)
		}
	}
}
