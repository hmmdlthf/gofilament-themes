package themes

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
)

func starterFS() fstest.MapFS {
	return fstest.MapFS{
		"themes/market/theme.json": {Data: []byte(`{"name":"Market","category":"Grocery","preview_image_url":"/assets/market.svg",
			"defaults":{"css_vars":{"--accent":"#15803d"},"sections":{"landing":[{"id":"h","type":"hero","enabled":true}]}}}`)},
		"themes/market/theme.css":    {Data: []byte(".hero{border-radius:0}")},
		"themes/market/landing.html": {Data: []byte(`<h1>Market {{.Name}}</h1>`)},
		"themes/broken/theme.json":   {Data: []byte(`{"name":"Broken"}`)},
		"themes/broken/landing.html": {Data: []byte(`{{.Missing.Field}}`)},
		"themes/notatheme/readme.md": {Data: []byte(`x`)},
	}
}

func TestLoadPackages(t *testing.T) {
	pkgs, err := LoadPackages(starterFS(), "themes")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 2 || pkgs[1].Slug != "market" || pkgs[1].Defaults.CSS != ".hero{border-radius:0}" ||
		pkgs[1].Slots["landing"] == "" || pkgs[1].Defaults.Sections["landing"][0].Type != "hero" {
		t.Fatalf("packages: %+v", pkgs)
	}
}

func TestSeedInstallAndStyle(t *testing.T) {
	st := newMemStore()
	var installed []string
	eng := NewEngine(Config{Contract: testContract(), Store: st,
		OnInstall: func(_ context.Context, tid string, th Theme, o InstallOptions) error {
			if o.ApplyDefaults {
				installed = append(installed, tid+":"+th.Defaults.Sections["landing"][0].Type)
			}
			return nil
		}})
	ctx := context.Background()
	pkgs, _ := LoadPackages(starterFS(), "themes")

	res, err := eng.SeedThemes(ctx, pkgs, false)
	if err != nil {
		t.Fatal(err)
	}
	if res[0].Action != "created" || len(res[0].Errors) == 0 || res[1].Action != "created" || len(res[1].Errors) != 0 {
		t.Fatalf("first run: %+v", res)
	}
	market, _ := st.GetTheme(ctx, res[1].ThemeID)
	if !market.IsSystem || market.OwnerTenantID != nil || market.ModerationStatus != ModerationApproved || market.Category != "Grocery" {
		t.Fatalf("system theme: %+v", market)
	}

	// second run: nothing changes; with update and a changed package, a new version
	if res, _ := eng.SeedThemes(ctx, pkgs, false); res[1].Action != "skipped" {
		t.Fatalf("rerun: %+v", res)
	}
	if res, _ := eng.SeedThemes(ctx, pkgs, true); res[1].Action != "unchanged" {
		t.Fatalf("update, same package: %+v", res)
	}
	pkgs[1].Slots["landing"] = `<h1>Market v2</h1>`
	if res, _ := eng.SeedThemes(ctx, pkgs, true); res[1].Action != "updated" {
		t.Fatalf("update, changed package: %+v", res)
	}
	if th, _ := st.GetTheme(ctx, market.ID); th.ActiveVersion != 2 {
		t.Fatalf("active version: %d", th.ActiveVersion)
	}

	// install: system themes follow their active version; defaults applied on request
	if _, err := eng.Install(ctx, "t1", market.ID, InstallOptions{ApplyDefaults: true}); err != nil {
		t.Fatal(err)
	}
	b, _ := eng.RenderToBuffer(ctx, "t1", 0, "landing", map[string]any{"Name": "x"})
	if string(b) != `<h1>Market v2</h1>` {
		t.Fatalf("render: %s", b)
	}
	if strings.Join(installed, ",") != "t1:hero" {
		t.Fatalf("on install: %v", installed)
	}
	style := string(eng.InstalledStyle(ctx, "t1"))
	if !strings.Contains(style, "--accent:#15803d;") || !strings.Contains(style, ".hero{border-radius:0}") {
		t.Fatalf("style: %s", style)
	}
	if err := eng.Uninstall(ctx, "t1"); err != nil || eng.InstalledStyle(ctx, "t1") != "" {
		t.Fatalf("uninstall: %v", err)
	}
}

func TestStyleCSSDropsUnsafe(t *testing.T) {
	got := string(StyleCSS(map[string]string{
		"--ok": "#fff", "bad": "red", "--x": "red;}body{display:none", "--js": "url(javascript:alert(1))",
	}, "a{color:red}</style><script>alert(1)</script>"))
	if got != ":root{--ok:#fff;}" {
		t.Fatalf("got %q", got)
	}
}
