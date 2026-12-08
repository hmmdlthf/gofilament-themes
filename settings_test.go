package themes

import (
	"context"
	"html/template"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
)

func heroSpec() SectionSpec {
	return SectionSpec{Type: "hero", Label: "Hero", Max: 1, Settings: []SettingSpec{
		{Key: "heading", Kind: SettingText, Required: true, MaxLength: 20},
		{Key: "image", Kind: SettingImage},
		{Key: "button_link", Kind: SettingURL, Default: "/shop"},
		{Key: "align", Kind: SettingSelect, Default: "left", Options: []SettingOption{{Value: "left"}, {Value: "center"}}},
		{Key: "height", Kind: SettingNumber, Min: FloatPtr(200), Max: FloatPtr(900)},
		{Key: "dark", Kind: SettingToggle},
		{Key: "tint", Kind: SettingColor},
		{Key: "products", Kind: SettingProducts, MaxItems: 3},
		{Key: "collection", Kind: SettingRef, RefType: "collection"},
		{Key: "slides", Kind: SettingList, MaxItems: 2, Fields: []SettingSpec{
			{Key: "title", Kind: SettingText, Required: true},
			{Key: "link", Kind: SettingURL},
		}},
	}}
}

func TestNormalizeSettings(t *testing.T) {
	got, errs := NormalizeSettings(heroSpec(), map[string]any{
		"heading": "  Hello  ", "image": "https://cdn.example/x.jpg", "align": "center",
		"height": "480", "dark": "true", "tint": "#ABCDEF", "products": []any{float64(3), "4", float64(3)},
		"collection": "summer-edit", "slides": []any{map[string]any{"title": "A", "link": "#top", "junk": 1}},
		"unknown": "dropped",
	})
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	want := map[string]any{
		"heading": "Hello", "image": "https://cdn.example/x.jpg", "button_link": "/shop", "align": "center",
		"height": 480.0, "dark": true, "tint": "#abcdef", "products": []int64{3, 4}, "collection": "summer-edit",
		"slides": []any{map[string]any{"title": "A", "link": "#top"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}

	_, errs = NormalizeSettings(heroSpec(), map[string]any{
		"heading": strings.Repeat("x", 21), "image": "javascript:alert(1)", "align": "right", "height": 100,
		"tint": "red", "products": []any{1, 2, 3, 4}, "collection": "a b",
		"slides": []any{map[string]any{"link": "/x"}, map[string]any{"title": "b"}, map[string]any{"title": "c"}},
	})
	joined := strings.Join(errs, "\n")
	for _, want := range []string{"heading must be at most 20", "image must be an http(s) image URL", "align must be one of: left, center",
		"height must be at least 200", "tint must be a colour", "products can have at most 3", "collection must be an id or slug", "slides can have at most 2"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in:\n%s", want, joined)
		}
	}
	_, errs = NormalizeSettings(heroSpec(), map[string]any{"slides": []any{map[string]any{"link": "/x"}}})
	if j := strings.Join(errs, "|"); !strings.Contains(j, "heading is required") || !strings.Contains(j, "slides.0.title is required") {
		t.Fatalf("required errors: %v", errs)
	}
}

func TestNormalizeSections(t *testing.T) {
	slot := SlotSpec{Name: "landing", SectionSpecs: []SectionSpec{heroSpec(), {Type: "faq", Label: "FAQ"}}}
	out, errs := NormalizeSections(slot, []SectionInstance{
		{Type: "hero", Enabled: true, Settings: map[string]any{"heading": "Hi"}},
		{ID: "keep", Type: "faq", Enabled: false},
		{Type: "hero", Enabled: true, Settings: map[string]any{"heading": "Again"}},
		{Type: "mystery", Enabled: true},
	})
	if len(out) != 4 || out[0].ID == "" || out[1].ID != "keep" || out[0].Settings["button_link"] != "/shop" {
		t.Fatalf("out: %+v", out)
	}
	j := strings.Join(errs, "\n")
	if !strings.Contains(j, "at most 1 Hero") || !strings.Contains(j, "section 4 (mystery): unknown section type") || len(errs) != 2 {
		t.Fatalf("errors: %v", errs)
	}
}

func TestSectionPartialsAndFallback(t *testing.T) {
	type page struct{ SectionItems []SectionData }
	c := Contract{
		AppName: "Shop", Version: "v2",
		DefaultFS: fstest.MapFS{"landing.html": {Data: []byte(
			`{{define "section-hero"}}<h1>default {{.Setting "heading"}}</h1>{{end}}` +
				`{{define "section-faq"}}<dl>default faq</dl>{{end}}` +
				`<main>{{range .SectionItems}}{{section .}}{{end}}</main>`)}},
		DefaultMap: map[string]string{"landing": "landing.html"},
		Slots: []SlotSpec{{Name: "landing", SectionSpecs: []SectionSpec{heroSpec(), {Type: "faq", Label: "FAQ"}},
			MockData: page{SectionItems: []SectionData{{Type: "hero", Settings: map[string]any{"heading": "Mock"}}, {Type: "faq"}}}}},
	}
	st := newMemStore()
	eng := NewEngine(Config{Contract: c, Store: st})
	ctx := context.Background()
	data := page{SectionItems: []SectionData{{Type: "hero", Settings: map[string]any{"heading": "<Hi>"}}, {Type: "faq"}, {Type: "gone"}}}

	// No theme: the default renders both partials, escaped.
	b, err := eng.RenderToBuffer(ctx, "t1", 0, "landing", data)
	if err != nil || string(b) != `<main><h1>default &lt;Hi&gt;</h1><dl>default faq</dl></main>` {
		t.Fatalf("default: %v %s", err, b)
	}

	// A theme that restyles only the hero; faq falls back to the default.
	src := `{{define "section-hero"}}<header class="mine">{{.Setting "heading"}}</header>{{end}}<div>{{range .SectionItems}}{{section .}}{{end}}</div>`
	res := eng.Validate("landing", src, VisibilityPrivate)
	if !res.Passed || len(res.Warnings) != 0 {
		t.Fatalf("validate: %+v", res)
	}
	th, _ := st.CreateTheme(ctx, Theme{Name: "T", ActiveVersion: 1, DraftVersion: 1})
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: 1, SlotName: "landing", HTMLContent: src, ValidationPassed: true})
	_ = st.SetInstall(ctx, ThemeInstall{TenantID: "t1", ThemeID: th.ID, PinnedVersion: 1})
	b, err = eng.RenderToBuffer(ctx, "t1", 0, "landing", data)
	if err != nil || string(b) != `<div><header class="mine">&lt;Hi&gt;</header><dl>default faq</dl></div>` {
		t.Fatalf("theme: %v %s", err, b)
	}

	// Section names compared via .Type in an items loop are checked too.
	bad := `{{range .SectionItems}}{{if eq .Type "heroo"}}x{{end}}{{end}}`
	if w := eng.Validate("landing", bad, VisibilityPrivate).Warnings; len(w) != 1 || !strings.Contains(w[0], `"heroo" is never sent`) {
		t.Fatalf("warnings: %v", w)
	}
}

func TestPromptDocumentsSections(t *testing.T) {
	c := Contract{AppName: "Shop", FuncMap: template.FuncMap{}, Slots: []SlotSpec{{Name: "landing", SectionSpecs: []SectionSpec{heroSpec()}}}}
	p := BuildMasterPrompt(c, PromptOptions{})
	for _, want := range []string{"{{range .SectionItems}}{{section .}}{{end}}", "`hero` (Hero)", ".Settings.heading (text)", ".Settings.title (text)"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if doc := BuildContractDoc(c); len(doc.Slots[0].SectionTypes) != 1 || doc.Funcs[len(doc.Funcs)-1] != "section" {
		t.Errorf("doc: %+v", doc)
	}
}
