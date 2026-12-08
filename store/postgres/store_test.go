package postgres

import (
	"context"
	"database/sql"
	"html/template"
	"os"
	"testing"

	_ "github.com/lib/pq"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// TestStoreSystemThemes runs against a real PostgreSQL (THEMES_TEST_DB_URL,
// an empty database it may change): migrations, seeding, defaults, the
// library listing, forking and installs.
func TestStoreSystemThemes(t *testing.T) {
	url := os.Getenv("THEMES_TEST_DB_URL")
	if url == "" {
		t.Skip("THEMES_TEST_DB_URL is not set")
	}
	db, err := sql.Open("postgres", url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS public.storefront_theme_installs, public.storefront_theme_templates, public.storefront_themes CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, db); err != nil { // idempotent
		t.Fatal(err)
	}
	st := NewStore(db)
	eng := themes.NewEngine(themes.Config{Store: st, Contract: themes.Contract{Version: "v2", FuncMap: template.FuncMap{},
		Slots: []themes.SlotSpec{{Name: "landing", MockData: map[string]any{}}}}})

	pkgs := []themes.ThemePackage{{Slug: "market", Name: "Market", Category: "Grocery", PreviewImageURL: "/a/market.svg",
		Defaults: themes.ThemeDefaults{CSSVars: map[string]string{"--accent": "#15803d"}, CSS: ".x{}",
			Sections: map[string][]themes.SectionInstance{"landing": {{ID: "h", Type: "hero", Enabled: true}}}},
		Slots: map[string]string{"landing": "<h1>Market</h1>"}}}
	res, err := eng.SeedThemes(ctx, pkgs, false)
	if err != nil || res[0].Action != "created" {
		t.Fatalf("seed: %v %+v", err, res)
	}
	if res, _ := eng.SeedThemes(ctx, pkgs, false); res[0].Action != "skipped" {
		t.Fatalf("reseed: %+v", res)
	}
	th, err := st.FindSystemTheme(ctx, "market")
	if err != nil || !th.IsSystem || th.Category != "Grocery" || th.Defaults.CSS != ".x{}" ||
		th.Defaults.Sections["landing"][0].Type != "hero" || th.OwnerTenantID != nil {
		t.Fatalf("system theme: %v %+v", err, th)
	}

	lib, total, err := st.ListThemes(ctx, "", "", themes.ThemeFilter{Scope: "library", Category: "Grocery"})
	if err != nil || total != 1 || lib[0].ID != th.ID {
		t.Fatalf("library: %v %d %+v", err, total, lib)
	}

	tenant := "11111111-1111-1111-1111-111111111111"
	fork, err := st.ForkTheme(ctx, th.ID, tenant, "", "Shop", "", themes.VisibilityPrivate)
	if err != nil || fork.IsSystem || fork.Category != "Grocery" || fork.Defaults.CSS != ".x{}" || fork.PreviewImageURL != "/a/market.svg" {
		t.Fatalf("fork: %v %+v", err, fork)
	}

	if _, err := eng.Install(ctx, tenant, th.ID, themes.InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if css := string(eng.InstalledStyle(ctx, tenant)); css == "" {
		t.Fatal("installed style is empty")
	}
	pkgs[0].Slots["landing"] = "<h1>Market v2</h1>"
	if res, _ := eng.SeedThemes(ctx, pkgs, true); res[0].Action != "updated" {
		t.Fatalf("update: %+v", res)
	}
	b, err := eng.RenderToBuffer(ctx, tenant, 0, "landing", map[string]any{})
	if err != nil || string(b) != "<h1>Market v2</h1>" {
		t.Fatalf("installs follow the active version: %v %s", err, b)
	}
}
