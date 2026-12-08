package themes_test

import (
	"context"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/golaravel/golaravel/pkg/mcp"

	themes "github.com/hmmdlthf/gofilament-themes"
)

type memSections map[string][]themes.SectionInstance

func (m memSections) GetSections(_ context.Context, tid, slot string) ([]themes.SectionInstance, error) {
	return m[tid+"/"+slot], nil
}
func (m memSections) SaveSections(_ context.Context, tid, slot string, s []themes.SectionInstance) error {
	m[tid+"/"+slot] = s
	return nil
}

func TestSectionTools(t *testing.T) {
	secs := memSections{}
	eng := themes.NewEngine(themes.Config{
		Store: newMCPMemStore(), PreviewSecret: "s", Sections: secs,
		Contract: themes.Contract{AppName: "Shop", Version: "v2", FuncMap: template.FuncMap{},
			Slots: []themes.SlotSpec{{Name: "landing", SectionSpecs: []themes.SectionSpec{
				{Type: "hero", Label: "Hero", Max: 1, Settings: []themes.SettingSpec{{Key: "heading", Kind: themes.SettingText, Required: true}}},
				{Type: "faq", Label: "FAQ"},
			}}}},
	})
	srv := mcp.NewServer(mcp.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Authenticate: func(r *http.Request) (*mcp.Caller, error) {
			return &mcp.Caller{TenantID: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Scopes: []string{"read", "write"}}, nil
		},
	})
	srv.Register(themes.MCPProvider(themes.MCPOptions{Engine: eng}))

	var names []string
	for _, tl := range rpc(t, srv, "t1", "tools/list", nil).Result.Tools {
		names = append(names, tl.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "themes_sections_get,themes_sections_save") {
		t.Fatalf("tools: %v", names)
	}

	bad := call(t, srv, "t1", "themes_sections_save", map[string]any{"sections": []any{
		map[string]any{"type": "hero", "enabled": true, "settings": map[string]any{}},
	}})
	if !bad.Result.IsError || !strings.Contains(bad.text(), "heading is required") || len(secs) != 0 {
		t.Fatalf("invalid save must not store: %+v %v", bad, secs)
	}

	ok := call(t, srv, "t1", "themes_sections_save", map[string]any{"sections": []any{
		map[string]any{"type": "hero", "enabled": true, "settings": map[string]any{"heading": "Welcome"}},
		map[string]any{"type": "faq", "enabled": false},
	}})
	if ok.Result.IsError || len(secs["t1/landing"]) != 2 || secs["t1/landing"][0].Settings["heading"] != "Welcome" || secs["t1/landing"][0].ID == "" {
		t.Fatalf("save: %+v %+v", ok, secs)
	}

	got := call(t, srv, "t1", "themes_sections_get", nil)
	if got.Result.IsError || !strings.Contains(got.text(), `"Welcome"`) || !strings.Contains(got.text(), `"available_types"`) {
		t.Fatalf("get: %s", got.text())
	}
	if other := call(t, srv, "t2", "themes_sections_get", nil); strings.Contains(other.text(), "Welcome") {
		t.Fatalf("another workspace sees t1's sections: %s", other.text())
	}
}
