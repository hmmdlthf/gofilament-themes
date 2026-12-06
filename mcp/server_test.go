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

func TestMCPLifecycleAndToolSchemas(t *testing.T) {
	eng := themes.NewEngine(themes.Config{
		Store: newMCPMemStore(),
		Contract: themes.Contract{
			AppName: "Shop",
			Version: "v1",
			Slots:   []themes.SlotSpec{{Name: "landing"}, {Name: "pdp"}},
		},
	})
	srv := NewServer(eng, func(*http.Request) (string, string, string, string, bool) {
		return "tenant-1", "", "Shop", "https://shop.test", true
	})
	post := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp/themes", strings.NewReader(body))
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// initialize echoes a supported client version, falls back to the newest otherwise.
	for requested, want := range map[string]string{"2025-03-26": "2025-03-26", "2024-11-05": "2024-11-05", "2025-06-18": "2025-06-18", "1999-01-01": "2025-11-25"} {
		rec := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + requested + `"}}`)
		if !strings.Contains(rec.Body.String(), `"protocolVersion":"`+want+`"`) {
			t.Fatalf("initialize %s: want %s, got %s", requested, want, rec.Body.String())
		}
	}

	// Notifications get 202 and no body.
	rec := post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("notification: want 202 empty, got %d %q", rec.Code, rec.Body.String())
	}

	// ping returns an empty result with the same id.
	rec = post(`{"jsonrpc":"2.0","id":"p1","method":"ping"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":"p1","result":{}`) {
		t.Fatalf("ping: got %d %s", rec.Code, rec.Body.String())
	}

	// Every tool has an object inputSchema; slot_name lists the contract slots.
	rec = post(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var out struct {
		Result struct {
			Tools []struct {
				Name        string         `json:"name"`
				InputSchema map[string]any `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Result.Tools) != 5 {
		t.Fatalf("want 5 tools, got %d", len(out.Result.Tools))
	}
	for _, tool := range out.Result.Tools {
		if tool.InputSchema["type"] != "object" {
			t.Fatalf("tool %s: inputSchema.type = %v", tool.Name, tool.InputSchema["type"])
		}
		if tool.Name == "theme_upsert_slot" {
			props := tool.InputSchema["properties"].(map[string]any)
			enum, _ := json.Marshal(props["slot_name"].(map[string]any)["enum"])
			if string(enum) != `["landing","pdp"]` {
				t.Fatalf("slot_name enum = %s", enum)
			}
		}
	}
}
