package themes

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/hmmdlthf/golaravel/pkg/ai/photoprompt"
)

func TestPhotoStyles(t *testing.T) {
	fsys := fstest.MapFS{
		"t/market/theme.json": {Data: []byte(`{"name":"Market","defaults":{"css_vars":{"--accent":"#15803d"},
			"photo_styles":[{"key":"crate","name":"Wooden crate","background":"A wall in {accent}"}]}}`)},
		"t/plain/theme.json": {Data: []byte(`{"name":"Plain"}`)},
	}
	pkgs, err := LoadPackages(fsys, "t")
	if err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(Config{Contract: testContract(), Store: newMemStore(),
		PhotoStyles: func(_ context.Context, _ string, th *Theme) []photoprompt.Style {
			if th == nil {
				return []photoprompt.Style{{Key: "default"}}
			}
			return []photoprompt.Style{{Key: "for-" + th.Slug}}
		}})
	ctx := context.Background()
	seeded, err := eng.SeedThemes(ctx, pkgs, false)
	if err != nil {
		t.Fatal(err)
	}
	first := func() string {
		t.Helper()
		th, _, err := eng.InstalledTheme(ctx, "t1")
		if err != nil {
			t.Fatal(err)
		}
		return eng.PhotoStyles(ctx, "t1", th)[0].Key
	}
	if got := first(); got != "default" {
		t.Fatalf("no theme: %s", got)
	}
	if _, err := eng.Install(ctx, "t1", seeded[0].ThemeID, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := first(); got != "crate" {
		t.Fatalf("theme with styles: %s", got)
	}
	if _, vars, _ := eng.InstalledTheme(ctx, "t1"); vars["--accent"] != "#15803d" {
		t.Fatalf("vars: %v", vars)
	}
	if _, err := eng.Install(ctx, "t1", seeded[1].ThemeID, InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := first(); got != "for-plain" {
		t.Fatalf("theme without styles: %s", got)
	}

	fsys["t/market/theme.json"].Data = []byte(`{"name":"M","defaults":{"photo_styles":[{"key":"a","name":"A"},{"key":"a","name":"B"}]}}`)
	if _, err := LoadPackages(fsys, "t"); err == nil {
		t.Fatal("two styles with one key were accepted")
	}
}
