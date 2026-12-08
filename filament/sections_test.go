package themesfilament

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/golaravel/pkg/storage"

	themes "github.com/hmmdlthf/gofilament-themes"
)

func specs() []themes.SectionSpec {
	return []themes.SectionSpec{
		{Type: "hero", Label: "Hero", Max: 1, Settings: []themes.SettingSpec{
			{Key: "heading", Kind: themes.SettingText, MaxLength: 80},
			{Key: "image", Kind: themes.SettingImage},
			{Key: "layout", Kind: themes.SettingSelect, Default: "split", Options: []themes.SettingOption{{Value: "split"}, {Value: "full"}}},
		}},
		{Type: "faq", Label: "FAQ", Settings: []themes.SettingSpec{
			{Key: "items", Kind: themes.SettingList, Fields: []themes.SettingSpec{
				{Key: "question", Kind: themes.SettingText, Required: true},
				{Key: "photo", Kind: themes.SettingImage},
			}},
			{Key: "products", Kind: themes.SettingProducts},
		}},
	}
}

func TestBuilderSchema(t *testing.T) {
	b := SectionsBuilder("homepage_sections", specs(), Options{})
	raw, _ := json.Marshal(forms.Describe(context.Background(), []forms.Component{b}))
	s := string(raw)
	for _, want := range []string{`"type":"builder"`, `"name":"hero"`, `"max_items":1`, `"name":"section_enabled"`, `"name":"items"`, `"type":"image"`} {
		if !strings.Contains(s, want) {
			t.Errorf("schema lacks %s", want)
		}
	}
}

func TestRowsRoundTrip(t *testing.T) {
	restore := storage.Swap("public", storage.NewMemoryDriver("/storage"))
	defer restore()

	stored := []themes.SectionInstance{
		{ID: "a1", Type: "hero", Enabled: true, Settings: map[string]any{"heading": "Hi", "image": "/storage/sections/h.jpg", "layout": "full"}},
		{ID: "b2", Type: "faq", Enabled: false, Settings: map[string]any{"items": []any{map[string]any{"question": "Q?", "photo": "https://cdn.example/p.jpg"}}}},
	}
	rows := SectionRows(stored, specs(), Options{})
	hero := rows[0].(map[string]any)
	if hero["image"] != "sections/h.jpg" || hero["type"] != "hero" || hero["section_id"] != "a1" {
		t.Fatalf("hero row: %+v", hero)
	}

	// what the form posts back goes through the Builder's validation
	b := SectionsBuilder("homepage_sections", specs(), Options{})
	clean, err := forms.Validate(context.Background(), []forms.Component{b}, map[string]any{"homepage_sections": rows}, false)
	if err != nil {
		t.Fatal(err)
	}
	back := SectionsFromRows(clean["homepage_sections"], specs(), Options{})
	norm, errs := themes.NormalizeSections(themes.SlotSpec{Name: "landing", SectionSpecs: specs()}, back)
	if len(errs) > 0 {
		t.Fatalf("errors: %v", errs)
	}
	if !reflect.DeepEqual(norm[0].Settings, stored[0].Settings) || norm[0].ID != "a1" || !norm[0].Enabled {
		t.Fatalf("hero back: %+v", norm[0])
	}
	if norm[1].Enabled || norm[1].ID != "b2" {
		t.Fatalf("faq back: %+v", norm[1])
	}
	items := norm[1].Settings["items"].([]any)
	if items[0].(map[string]any)["photo"] != "https://cdn.example/p.jpg" {
		t.Fatalf("pasted URLs are kept: %+v", items)
	}
}

func TestProductIDsFromText(t *testing.T) {
	back := SectionsFromRows([]any{map[string]any{"type": "faq", "products": "3, 4,,5"}}, specs(), Options{})
	norm, errs := themes.NormalizeSections(themes.SlotSpec{SectionSpecs: specs()}, back)
	if len(errs) > 0 || !reflect.DeepEqual(norm[0].Settings["products"], []int64{3, 4, 5}) {
		t.Fatalf("%v %+v", errs, norm)
	}
}
