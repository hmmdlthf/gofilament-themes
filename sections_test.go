package themes

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestSectionNamesUsed(t *testing.T) {
	cases := map[string]struct {
		src  string
		want []string
	}{
		"dot":  {`{{range .Sections}}{{if eq . "hero"}}H{{else if eq . "featured"}}F{{end}}{{end}}`, []string{"featured", "hero"}},
		"var":  {`{{range $i, $s := .Sections}}{{if eq $s "about"}}A{{end}}{{if eq $.Style "bold"}}x{{end}}{{end}}`, []string{"about"}},
		"root": {`{{with .X}}{{range $.Sections}}{{if or (eq . "a") (eq . "b" "c")}}y{{end}}{{end}}{{end}}`, []string{"a", "b", "c"}},
		// Inside a nested range dot is no longer the section name.
		"nested": {`{{range .Sections}}{{if eq . "hero"}}{{range $.Items}}{{if eq . "nope"}}n{{end}}{{end}}{{end}}{{end}}`, []string{"hero"}},
		"none":   {`{{if eq .Style "bold"}}b{{end}}`, []string{}},
		"define": {`{{define "s"}}{{range .Sections}}{{if eq . "usp"}}u{{end}}{{end}}{{end}}{{template "s" .}}`, []string{"usp"}},
	}
	for name, c := range cases {
		got := SectionNamesUsed(c.src, "", nil)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestValidateWarnsAboutUnknownSections(t *testing.T) {
	type data struct{ Sections []string }
	slot := SlotSpec{
		Name:           "landing",
		MockData:       data{Sections: []string{"hero", "featured_products"}},
		Sections:       []string{"hero", "featured_products", "about"},
		SectionAliases: map[string]string{"featured": "featured_products"},
	}
	src := `{{range .Sections}}{{if eq . "hero"}}H{{else if eq . "featured"}}F{{else if eq . "branches"}}B{{end}}{{end}}`
	res := ValidateSlot(slot, nil, src, VisibilityPrivate, nil)
	if !res.Passed {
		t.Fatalf("section warnings must not fail validation: %v", res.Errors)
	}
	all := strings.Join(res.Warnings, "\n")
	if !strings.Contains(all, `"featured" is not a section name for slot "landing"; use "featured_products"`) {
		t.Errorf("missing alias warning: %v", res.Warnings)
	}
	if !strings.Contains(all, `"branches" is never sent`) {
		t.Errorf("missing unknown-section warning: %v", res.Warnings)
	}
	if strings.Contains(all, `"hero"`) {
		t.Errorf("hero is known, no warning expected: %v", res.Warnings)
	}
}

func TestWithSectionAliases(t *testing.T) {
	got := WithSectionAliases([]string{"hero", "featured_products", "featured_collections"},
		map[string]string{"featured": "featured_products", "collections": "featured_collections"})
	want := []string{"hero", "featured_products", "featured", "featured_collections", "collections"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := WithSectionAliases([]string{"a"}, nil); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("no aliases: got %v", got)
	}
}

func TestCheckTheme(t *testing.T) {
	c := testContract()
	c.Slots[0].Sections = []string{"hero"}
	st := newMemStore()
	eng := NewEngine(Config{Contract: c, Store: st})
	ctx := context.Background()
	th, _ := st.CreateTheme(ctx, Theme{Name: "Old", Visibility: VisibilityPrivate, ActiveVersion: 1, DraftVersion: 1})
	// landing: fine syntax but uses a field the contract no longer has.
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: 1, SlotName: "landing", HTMLContent: `<h1>{{.Gone}}</h1>`, ValidationPassed: true})
	// pdp: passes.
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: 1, SlotName: "pdp", HTMLContent: `<div id="pdp-img"></div><div id="pdp-price">{{.Name}}</div>`, ValidationPassed: true})

	chk, err := eng.CheckTheme(ctx, th.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if chk.OK || chk.Version != 1 || len(chk.Slots) != 2 {
		t.Fatalf("unexpected check: %+v", chk)
	}
	if chk.Slots[0].Slot != "landing" || chk.Slots[0].Passed {
		t.Errorf("landing should fail now: %+v", chk.Slots[0])
	}
	if !chk.Slots[1].Passed {
		t.Errorf("pdp should pass: %+v", chk.Slots[1])
	}
	if chk.Issues() != 1 || !strings.Contains(chk.Summary(), "1 slot(s) fail") {
		t.Errorf("summary: %d %q", chk.Issues(), chk.Summary())
	}
}
