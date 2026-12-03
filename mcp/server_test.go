package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	themes "github.com/hmmdlthf/gofilament-themes"
)

type mcpMemStore struct {
	themes   map[int64]*themes.Theme
	slots    map[string]*themes.ThemeTemplate
	installs map[string]*themes.ThemeInstall
	nextID   int64
}

func newMCPMemStore() *mcpMemStore {
	return &mcpMemStore{
		themes:   map[int64]*themes.Theme{},
		slots:    map[string]*themes.ThemeTemplate{},
		installs: map[string]*themes.ThemeInstall{},
		nextID:   1,
	}
}

func (m *mcpMemStore) ListThemes(_ context.Context, _, _ string, _ themes.ThemeFilter) ([]themes.Theme, int, error) {
	out := make([]themes.Theme, 0, len(m.themes))
	for _, t := range m.themes {
		out = append(out, *t)
	}
	return out, len(out), nil
}
func (m *mcpMemStore) GetTheme(_ context.Context, id int64) (*themes.Theme, error) {
	t, ok := m.themes[id]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return t, nil
}
func (m *mcpMemStore) CreateTheme(_ context.Context, t themes.Theme) (*themes.Theme, error) {
	t.ID = m.nextID
	m.nextID++
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *mcpMemStore) UpdateTheme(_ context.Context, t themes.Theme) (*themes.Theme, error) {
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *mcpMemStore) DeleteTheme(_ context.Context, id int64) error {
	delete(m.themes, id)
	return nil
}
func (m *mcpMemStore) GetSlotTemplate(_ context.Context, id int64, ver int, slot string) (*themes.ThemeTemplate, error) {
	t, ok := m.slots[string(rune(id))+"|"+string(rune(ver))+"|"+slot]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return t, nil
}
func (m *mcpMemStore) ListSlotTemplates(_ context.Context, _ int64, _ int) ([]themes.ThemeTemplate, error) {
	return nil, nil
}
func (m *mcpMemStore) UpsertSlotTemplate(_ context.Context, tpl themes.ThemeTemplate) (*themes.ThemeTemplate, error) {
	m.slots[string(rune(tpl.ThemeID))+"|"+string(rune(tpl.Version))+"|"+tpl.SlotName] = &tpl
	return &tpl, nil
}
func (m *mcpMemStore) PublishTheme(_ context.Context, id int64, sub bool) (*themes.Theme, error) {
	t := m.themes[id]
	t.ActiveVersion = t.DraftVersion
	if sub && t.Visibility == themes.VisibilityPublic {
		t.ModerationStatus = themes.ModerationPendingReview
	}
	return t, nil
}
func (m *mcpMemStore) ModerateTheme(_ context.Context, id int64, st themes.ModerationStatus, notes string) (*themes.Theme, error) {
	t := m.themes[id]
	t.ModerationStatus = st
	t.ModerationNotes = notes
	return t, nil
}
func (m *mcpMemStore) ForkTheme(_ context.Context, _ int64, _, _, _, _ string, _ themes.Visibility) (*themes.Theme, error) {
	return nil, nil
}
func (m *mcpMemStore) GetInstall(_ context.Context, tid string) (*themes.ThemeInstall, error) {
	i, ok := m.installs[tid]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return i, nil
}
func (m *mcpMemStore) SetInstall(_ context.Context, inst themes.ThemeInstall) error {
	m.installs[inst.TenantID] = &inst
	return nil
}
func (m *mcpMemStore) ClearInstall(_ context.Context, tid string) error {
	delete(m.installs, tid)
	return nil
}

func TestMCPThemeAuthoringLoop(t *testing.T) {
	st := newMCPMemStore()
	eng := themes.NewEngine(themes.Config{
		Store:         st,
		PreviewSecret: "mcp-secret",
		Contract: themes.Contract{
			AppName: "Shop",
			Version: "v1",
			FuncMap: template.FuncMap{},
			DefaultFS: fstest.MapFS{
				"pdp.html": {Data: []byte(`<div id="pdp-img">{{.Name}}</div>`)},
			},
			DefaultMap: map[string]string{"pdp": "pdp.html"},
			Slots: []themes.SlotSpec{{
				Name:          "pdp",
				Label:         "PDP",
				MockData:      struct{ Name string }{Name: "Ring"},
				RequiredHooks: []string{`id="pdp-img"`},
				AllowJS:       true,
			}},
		},
	})

	srv := NewServer(eng, func(r *http.Request) (string, string, string, string, bool) {
		if r.Header.Get("Authorization") != "Bearer test-tok" {
			return "", "", "", "", false
		}
		return "tenant-1", "", "Shop", "https://shop.test", true
	})

	call := func(method string, params any) map[string]any {
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  method,
			"params":  params,
		})
		req := httptest.NewRequest(http.MethodPost, "/mcp/themes", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-tok")
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s HTTP %d: %s", method, rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}

	initRes := call("initialize", nil)
	if initRes["result"] == nil {
		t.Fatalf("expected initialize result: %+v", initRes)
	}

	contractRes := call("resources/read", map[string]any{"uri": "themes://contract"})
	rawC, _ := json.Marshal(contractRes)
	if !strings.Contains(string(rawC), "pdp") {
		t.Fatalf("expected pdp in contract resource: %s", rawC)
	}

	createRes := call("tools/call", map[string]any{
		"name":      "theme_create",
		"arguments": map[string]any{"name": "AI Theme", "visibility": "public"},
	})
	rawCr, _ := json.Marshal(createRes)
	if !strings.Contains(string(rawCr), "AI Theme") {
		t.Fatalf("expected created theme: %s", rawCr)
	}

	// Invalid slot returns isError=true with actionable message
	badSlot := call("tools/call", map[string]any{
		"name":      "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "pdp", "html_content": "<div>No hook</div>"},
	})
	resMap := badSlot["result"].(map[string]any)
	if resMap["isError"] != true {
		t.Fatalf("expected isError=true for missing hook: %+v", badSlot)
	}

	// Self-corrected slot passes
	goodSlot := call("tools/call", map[string]any{
		"name":      "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "pdp", "html_content": `<div id="pdp-img">{{.Name}}</div>`},
	})
	if goodSlot["result"].(map[string]any)["isError"] != false {
		t.Fatalf("expected isError=false after fix: %+v", goodSlot)
	}

	// Publish & activate
	pubRes := call("tools/call", map[string]any{
		"name":      "theme_publish",
		"arguments": map[string]any{"theme_id": 1, "activate": true, "submit_public": true},
	})
	rawPub, _ := json.Marshal(pubRes)
	if !strings.Contains(string(rawPub), "pending_review") {
		t.Fatalf("expected pending_review after publish: %s", rawPub)
	}
}
