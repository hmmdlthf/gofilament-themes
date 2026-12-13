package themes

import (
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestRenderFuncsOverrideMoney(t *testing.T) {
	st := newMemStore()
	ctx := context.Background()
	th, _ := st.CreateTheme(ctx, Theme{Name: "Clay", ActiveVersion: 1, Visibility: VisibilityPublic})
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: 1, SlotName: "landing",
		HTMLContent: `<p>{{money .Price}}</p>`, ValidationPassed: true})
	_ = st.SetInstall(ctx, ThemeInstall{TenantID: "t1", ThemeID: th.ID, PinnedVersion: 1})

	c := testContract()
	c.DefaultFS = fstest.MapFS{"templates/landing.html": {Data: []byte(`<h1>{{money .Price}}</h1>`)},
		"templates/pdp.html": {Data: []byte(`<b>{{money .Price}}</b>`)}}
	eng := NewEngine(Config{Contract: c, Store: st})
	data := struct{ Price float64 }{Price: 10}
	usd := WithRenderFuncs(ctx, RenderFuncs{Key: "usd", Funcs: template.FuncMap{
		"money": func(float64) string { return "USD 1.00" },
		"evil":  func() string { return "x" },
	}})

	render := func(ctx context.Context, slot string) string {
		t.Helper()
		b, err := eng.RenderToBuffer(ctx, "t1", 0, slot, data)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for i := 0; i < 2; i++ { // second round comes from the cache
		if got := render(usd, "landing"); !strings.Contains(got, "USD 1.00") {
			t.Fatalf("theme slot with funcs: %s", got)
		}
		if got := render(ctx, "landing"); !strings.Contains(got, "10.00") || strings.Contains(got, "USD") {
			t.Fatalf("theme slot without funcs: %s", got)
		}
		if got := render(usd, "pdp"); !strings.Contains(got, "USD 1.00") {
			t.Fatalf("default slot with funcs: %s", got)
		}
		if got := render(ctx, "pdp"); !strings.Contains(got, "10.00") {
			t.Fatalf("default slot without funcs: %s", got)
		}
	}

	// RenderHTTP reads the funcs from the request context.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(usd)
	if err := eng.RenderHTTP(rec, req, "t1", "landing", data); err != nil || !strings.Contains(rec.Body.String(), "USD 1.00") {
		t.Fatal(err, rec.Body.String())
	}

	// A func the contract does not define can't be smuggled in.
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{ThemeID: th.ID, Version: 1, SlotName: "landing",
		HTMLContent: `<p>{{evil}}</p>`, ValidationPassed: true})
	eng.InvalidateTheme(th.ID)
	if got := render(usd, "landing"); strings.Contains(got, "<p>x</p>") {
		t.Fatalf("non-contract func was used: %s", got)
	}
}
