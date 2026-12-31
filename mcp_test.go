package themes_test

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	themes "github.com/hmmdlthf/gofilament-themes"
	"github.com/hmmdlthf/golaravel/pkg/mcp"
)

func newThemeConnector(t *testing.T, st themes.ThemeStore, allow bool) *mcp.Server {
	t.Helper()
	eng := themes.NewEngine(themes.Config{
		Store: st, PreviewSecret: "s",
		Contract: themes.Contract{AppName: "Shop", Version: "v1",
			FuncMap: template.FuncMap{"money": func(v float64) string { return "$" }},
			Slots: []themes.SlotSpec{{Name: "catalog", MockData: map[string]any{"Store": "Shop"},
				RequiredHooks: []string{"/api/cart/items"}}}},
	})
	srv := mcp.NewServer(mcp.Options{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Authenticate: func(r *http.Request) (*mcp.Caller, error) {
			tenant := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			return &mcp.Caller{TenantID: tenant, Scopes: []string{"read", "write"}, ClientName: "TestAI"}, nil
		},
	})
	srv.Register(themes.MCPProvider(themes.MCPOptions{
		Engine:      eng,
		Allow:       func(context.Context, *mcp.Caller) bool { return allow },
		PreviewBase: func(_ context.Context, tid string) string { return "https://" + tid + ".shop.test" },
		Branding: func(_ context.Context, tid string) themes.Branding {
			return themes.Branding{Name: "Store " + tid, Currency: "SAR"}
		},
	}))
	return srv
}

type out struct {
	Result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		Tools     []struct{ Name string } `json:"tools"`
		Contents  []struct{ Text string } `json:"contents"`
		Resources []struct{ URI string }  `json:"resources"`
	} `json:"result"`
	Error *struct{ Message string } `json:"error"`
}

func (o out) text() string {
	if len(o.Result.Content) == 0 {
		return ""
	}
	return o.Result.Content[0].Text
}

func rpc(t *testing.T, srv http.Handler, tenant, method string, params any) out {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/app/mcp", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+tenant)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	var o out
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil {
		t.Fatalf("%s: %s", method, rec.Body.String())
	}
	return o
}

func call(t *testing.T, srv http.Handler, tenant, tool string, args map[string]any) out {
	t.Helper()
	return rpc(t, srv, tenant, "tools/call", map[string]any{"name": tool, "arguments": args})
}

const slotOK = `<main>{{.Store}}<form method="post" action="/api/cart/items"><button>Add</button></form></main>`

func TestThemeToolsAuthoringLoop(t *testing.T) {
	st := newMCPMemStore()
	srv := newThemeConnector(t, st, true)

	var names []string
	for _, tl := range rpc(t, srv, "t1", "tools/list", nil).Result.Tools {
		names = append(names, tl.Name)
	}
	if strings.Join(names, ",") != "themes_list,themes_create,themes_upsert_slot,themes_save_style,themes_preview_url,themes_publish,themes_install,themes_uninstall" {
		t.Fatalf("tools: %v", names)
	}
	if res := rpc(t, srv, "t1", "resources/read", map[string]any{"uri": "themes://brand"}); !strings.Contains(res.Result.Contents[0].Text, "Store t1") {
		t.Fatalf("brand: %+v", res)
	}

	o := call(t, srv, "t1", "themes_create", map[string]any{"name": "Summer"})
	var created struct{ Theme themes.Theme }
	_ = json.Unmarshal([]byte(o.text()), &created)
	if o.Result.IsError || created.Theme.ID == 0 || *created.Theme.OwnerTenantID != "t1" || created.Theme.AuthorName != "AI author" {
		t.Fatalf("create: %s", o.text())
	}
	id := created.Theme.ID

	if o = call(t, srv, "t1", "themes_upsert_slot", map[string]any{"theme_id": id, "slot_name": "nope", "html_content": "x"}); !o.Result.IsError || !strings.Contains(o.text(), "valid slots: catalog") {
		t.Fatalf("bad slot: %s", o.text())
	}
	if o = call(t, srv, "t1", "themes_upsert_slot", map[string]any{"theme_id": id, "slot_name": "catalog", "html_content": "<main>{{.Store}}</main>"}); !o.Result.IsError || !strings.Contains(o.text(), `"validation_passed":false`) {
		t.Fatalf("missing hook: %s", o.text())
	}
	if o = call(t, srv, "t1", "themes_upsert_slot", map[string]any{"theme_id": "" + jsonID(id), "slot_name": "catalog", "html_content": slotOK}); o.Result.IsError || strings.Contains(o.text(), "Add</button>") {
		t.Fatalf("upsert: %s", o.text())
	}
	// Another workspace cannot touch it.
	if o = call(t, srv, "t2", "themes_upsert_slot", map[string]any{"theme_id": id, "slot_name": "catalog", "html_content": slotOK}); !o.Result.IsError || !strings.Contains(o.text(), "another store") {
		t.Fatalf("other tenant: %s", o.text())
	}
	if o = call(t, srv, "t2", "themes_preview_url", map[string]any{"theme_id": id}); !o.Result.IsError {
		t.Fatalf("other tenant preview: %s", o.text())
	}
	if o = call(t, srv, "t1", "themes_preview_url", map[string]any{"theme_id": id}); !strings.Contains(o.text(), "https://t1.shop.test/") {
		t.Fatalf("preview: %s", o.text())
	}
	if o = call(t, srv, "t1", "themes_publish", map[string]any{"theme_id": id, "activate": true}); o.Result.IsError || !strings.Contains(o.text(), `"activated":true`) {
		t.Fatalf("publish: %s", o.text())
	}
	if inst, _ := st.GetInstall(context.Background(), "t1"); inst == nil || inst.ThemeID != id {
		t.Fatalf("not installed: %+v", inst)
	}
}

func TestThemeToolsHiddenWithoutWorkspaceOrAddOn(t *testing.T) {
	off := newThemeConnector(t, newMCPMemStore(), false)
	if tools := rpc(t, off, "t1", "tools/list", nil).Result.Tools; len(tools) != 0 {
		t.Fatalf("listed without the add-on: %v", tools)
	}
	if o := call(t, off, "t1", "themes_list", nil); !o.Result.IsError {
		t.Fatalf("called without the add-on: %s", o.text())
	}
	on := newThemeConnector(t, newMCPMemStore(), true)
	if tools := rpc(t, on, "", "tools/list", nil).Result.Tools; len(tools) != 0 {
		t.Fatalf("listed without a workspace: %v", tools)
	}
	if res := rpc(t, on, "", "resources/list", nil).Result.Resources; len(res) != 0 {
		t.Fatalf("resources without a workspace: %v", res)
	}
}

func jsonID(id int64) string { b, _ := json.Marshal(id); return string(b) }

func TestSaveThemeStyle(t *testing.T) {
	ctx := context.Background()
	st := newMCPMemStore()
	srv := newThemeConnector(t, st, true)
	owner := "t1"
	th, err := st.CreateTheme(ctx, themes.Theme{OwnerTenantID: &owner, Name: "Own", ActiveVersion: 1, DraftVersion: 1,
		Defaults: themes.ThemeDefaults{CSSVars: map[string]string{"--accent": "#111111"}, PhotoStyles: nil}})
	if err != nil {
		t.Fatal(err)
	}
	save := func(tenant string, args map[string]any) out {
		args["theme_id"] = th.ID
		return call(t, srv, tenant, "themes_save_style", args)
	}
	if o := save("t2", map[string]any{"css": "a{}"}); !o.Result.IsError || !strings.Contains(o.text(), "another store") {
		t.Fatalf("other tenant: %s", o.text())
	}
	for _, bad := range []map[string]any{
		{},
		{"css": "@import url(https://x.test/a.css);"},
		{"css": "a{}</style>"},
		{"css": strings.Repeat("a", themes.MaxThemeCSS+1)},
		{"css_vars": map[string]any{"accent": "#fff"}},
		{"css_vars": map[string]any{"--accent": "red;}"}},
	} {
		if o := save("t1", bad); !o.Result.IsError {
			t.Fatalf("accepted %v: %.200s", bad, o.text())
		}
	}
	if o := save("t1", map[string]any{"css_vars": map[string]any{"--accent": "#222222"}}); o.Result.IsError || !strings.Contains(o.text(), `"live":false`) {
		t.Fatalf("not installed: %s", o.text())
	}

	// Installed: the copy Install made follows the theme, what the
	// workspace chose itself stays.
	eng := themes.NewEngine(themes.Config{Store: st})
	if err := st.SetInstall(ctx, themes.ThemeInstall{TenantID: "t1", ThemeID: th.ID, PinnedVersion: 1,
		CustomCSSVars: map[string]string{"--accent": "#222222", "--radius": "3px"}}); err != nil {
		t.Fatal(err)
	}
	css := "@font-face{font-family:X;src:url(https://fonts.test/x.woff2)}"
	if o := save("t1", map[string]any{"css_vars": map[string]any{"--accent": "#40108f", "--radius": "14px"}, "css": css}); o.Result.IsError || !strings.Contains(o.text(), `"live":true`) {
		t.Fatalf("installed: %s", o.text())
	}
	got := string(eng.InstalledStyle(ctx, "t1"))
	for _, want := range []string{"--accent:#40108f", "--radius:3px", css} {
		if !strings.Contains(got, want) {
			t.Fatalf("style %q has no %s", got, want)
		}
	}
}
