package themes

import (
	"archive/zip"
	"bytes"
	"context"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type memStore struct {
	themes   map[int64]*Theme
	slots    map[string]*ThemeTemplate
	installs map[string]*ThemeInstall
	nextID   int64
}

func newMemStore() *memStore {
	return &memStore{
		themes:   map[int64]*Theme{},
		slots:    map[string]*ThemeTemplate{},
		installs: map[string]*ThemeInstall{},
		nextID:   1,
	}
}

func slotKey(themeID int64, ver int, slot string) string {
	return string(rune(themeID)) + "|" + string(rune(ver)) + "|" + slot
}

func (m *memStore) ListThemes(_ context.Context, _, _ string, _ ThemeFilter) ([]Theme, int, error) {
	return nil, 0, nil
}
func (m *memStore) FindSystemTheme(_ context.Context, slug string) (*Theme, error) {
	for _, t := range m.themes {
		if t.IsSystem && t.Slug == slug {
			c := *t
			return &c, nil
		}
	}
	return nil, ErrNotFound
}
func (m *memStore) SetActiveVersion(_ context.Context, id int64, v int) error {
	m.themes[id].ActiveVersion, m.themes[id].DraftVersion = v, v
	return nil
}
func (m *memStore) GetTheme(_ context.Context, id int64) (*Theme, error) {
	t, ok := m.themes[id]
	if !ok {
		return nil, ErrNotFound
	}
	return t, nil
}
func (m *memStore) CreateTheme(_ context.Context, t Theme) (*Theme, error) {
	t.ID = m.nextID
	m.nextID++
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *memStore) UpdateTheme(_ context.Context, t Theme) (*Theme, error) {
	m.themes[t.ID] = &t
	return &t, nil
}
func (m *memStore) DeleteTheme(_ context.Context, id int64) error {
	delete(m.themes, id)
	return nil
}
func (m *memStore) GetSlotTemplate(_ context.Context, themeID int64, ver int, slot string) (*ThemeTemplate, error) {
	t, ok := m.slots[slotKey(themeID, ver, slot)]
	if !ok {
		return nil, ErrNotFound
	}
	return t, nil
}
func (m *memStore) ListSlotTemplates(_ context.Context, themeID int64, ver int) ([]ThemeTemplate, error) {
	var out []ThemeTemplate
	for _, t := range m.slots {
		if t.ThemeID == themeID && t.Version == ver {
			out = append(out, *t)
		}
	}
	return out, nil
}
func (m *memStore) UpsertSlotTemplate(_ context.Context, tpl ThemeTemplate) (*ThemeTemplate, error) {
	m.slots[slotKey(tpl.ThemeID, tpl.Version, tpl.SlotName)] = &tpl
	return &tpl, nil
}
func (m *memStore) PublishTheme(_ context.Context, id int64, _ bool) (*Theme, error) {
	t := m.themes[id]
	t.ActiveVersion = t.DraftVersion
	return t, nil
}
func (m *memStore) ModerateTheme(_ context.Context, id int64, st ModerationStatus, notes string) (*Theme, error) {
	t := m.themes[id]
	t.ModerationStatus = st
	t.ModerationNotes = notes
	return t, nil
}
func (m *memStore) ForkTheme(_ context.Context, _ int64, _, _, _, _ string, _ Visibility) (*Theme, error) {
	return nil, nil
}
func (m *memStore) GetInstall(_ context.Context, tenantID string) (*ThemeInstall, error) {
	i, ok := m.installs[tenantID]
	if !ok {
		return nil, ErrNotFound
	}
	return i, nil
}
func (m *memStore) SetInstall(_ context.Context, inst ThemeInstall) error {
	m.installs[inst.TenantID] = &inst
	return nil
}
func (m *memStore) ClearInstall(_ context.Context, tenantID string) error {
	delete(m.installs, tenantID)
	return nil
}

func testContract() Contract {
	type mockPDP struct {
		Name  string
		Price float64
	}
	return Contract{
		AppName: "TestShop",
		Version: "v1",
		FuncMap: template.FuncMap{
			"money": func(v float64) string { return "10.00" },
		},
		DefaultFS: fstest.MapFS{
			"templates/landing.html": {Data: []byte(`<h1>Default Landing {{.Name}}</h1>`)},
			"templates/pdp.html":     {Data: []byte(`<div id="pdp-img"></div><div id="pdp-price">{{.Name}}</div>`)},
		},
		DefaultMap: map[string]string{
			"landing": "templates/landing.html",
			"pdp":     "templates/pdp.html",
		},
		Slots: []SlotSpec{
			{
				Name:     "landing",
				Label:    "Landing",
				MockData: mockPDP{Name: "Gold Chain", Price: 10},
				AllowJS:  true,
			},
			{
				Name:          "pdp",
				Label:         "PDP",
				MockData:      mockPDP{Name: "Gold Chain", Price: 10},
				RequiredHooks: []string{`id="pdp-img"`, `id="pdp-price"`},
				AllowJS:       true,
			},
		},
	}
}

func TestValidateSlot(t *testing.T) {
	c := testContract()
	pdp, _ := c.Slot("pdp")

	okRes := ValidateSlot(pdp, c.FuncMap, `<div id="pdp-img"></div><div id="pdp-price">{{.Name}} {{money .Price}}</div>`, VisibilityPublic, nil)
	if !okRes.Passed {
		t.Fatalf("expected valid template to pass, got errors: %v", okRes.Errors)
	}

	badField := ValidateSlot(pdp, c.FuncMap, `<div id="pdp-img"></div><div id="pdp-price">{{.MissingField}}</div>`, VisibilityPublic, nil)
	if badField.Passed {
		t.Fatalf("expected missing field to fail validation")
	}

	badHook := ValidateSlot(pdp, c.FuncMap, `<div>{{.Name}}</div>`, VisibilityPublic, nil)
	if badHook.Passed || len(badHook.Errors) == 0 {
		t.Fatalf("expected missing required hook to fail validation")
	}

	extScriptPub := ValidateSlot(pdp, c.FuncMap, `<div id="pdp-img"></div><div id="pdp-price"></div><script src="https://evil.example/skimmer.js"></script>`, VisibilityPublic, nil)
	if extScriptPub.Passed {
		t.Fatalf("expected disallowed external script to fail for public theme")
	}

	extScriptPriv := ValidateSlot(pdp, c.FuncMap, `<div id="pdp-img"></div><div id="pdp-price"></div><script src="https://evil.example/skimmer.js"></script>`, VisibilityPrivate, nil)
	if !extScriptPriv.Passed || len(extScriptPriv.Warnings) == 0 {
		t.Fatalf("expected disallowed external script to warn (not fail) for private theme, got: %+v", extScriptPriv)
	}
}

func TestPreviewSigning(t *testing.T) {
	secret := "super-secret"
	u := SignPreviewURL("https://shop.example/", 42, "tenant-a", 10*time.Minute, secret)
	req := httptest.NewRequest(http.MethodGet, u, nil)
	id, ok := VerifyPreviewRequest(req, "tenant-a", secret)
	if !ok || id != 42 {
		t.Fatalf("expected valid preview id 42, got %d (ok=%v)", id, ok)
	}
	if _, ok := VerifyPreviewRequest(req, "tenant-b", secret); ok {
		t.Fatalf("expected preview signature to fail for different tenant")
	}
}

func TestEngineRenderAndFallback(t *testing.T) {
	st := newMemStore()
	ctx := context.Background()
	th, _ := st.CreateTheme(ctx, Theme{Name: "Clay", ActiveVersion: 1, DraftVersion: 2, Visibility: VisibilityPublic})
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{
		ThemeID:          th.ID,
		Version:          1,
		SlotName:         "landing",
		HTMLContent:      `<main>Custom Landing {{.Name}}</main>`,
		ValidationPassed: true,
	})
	_, _ = st.UpsertSlotTemplate(ctx, ThemeTemplate{
		ThemeID:          th.ID,
		Version:          2,
		SlotName:         "landing",
		HTMLContent:      `<main>Draft Landing {{.Name}}</main>`,
		ValidationPassed: true,
	})
	_ = st.SetInstall(ctx, ThemeInstall{TenantID: "tenant-1", ThemeID: th.ID, PinnedVersion: 1})

	eng := NewEngine(Config{
		Contract:      testContract(),
		Store:         st,
		PreviewSecret: "secret-123",
	})

	data := struct {
		Name  string
		Price float64
	}{Name: "Ring", Price: 10}

	// Custom landing renders
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := eng.RenderHTTP(rec, req, "tenant-1", "landing", data); err != nil {
		t.Fatalf("RenderHTTP landing: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "Custom Landing Ring") {
		t.Fatalf("expected custom landing, got: %s", rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("expected text/html, got %q", ct)
	}

	// Unoverridden pdp falls back to DefaultFS
	recPDP := httptest.NewRecorder()
	if err := eng.RenderHTTP(recPDP, req, "tenant-1", "pdp", data); err != nil {
		t.Fatalf("RenderHTTP pdp fallback: %v", err)
	}
	if !strings.Contains(recPDP.Body.String(), "id=\"pdp-price\">Ring") {
		t.Fatalf("expected default pdp fallback, got: %s", recPDP.Body.String())
	}

	// Signed preview renders draft version 2
	prevURL := SignPreviewURL("/", th.ID, "tenant-1", 5*time.Minute, "secret-123")
	recPrev := httptest.NewRecorder()
	reqPrev := httptest.NewRequest(http.MethodGet, prevURL, nil)
	if err := eng.RenderHTTP(recPrev, reqPrev, "tenant-1", "landing", data); err != nil {
		t.Fatalf("RenderHTTP preview: %v", err)
	}
	if !strings.Contains(recPrev.Body.String(), "Draft Landing Ring") {
		t.Fatalf("expected draft landing in preview, got: %s", recPrev.Body.String())
	}
}

func TestBuildMasterPromptAndSchema(t *testing.T) {
	c := testContract()
	raw, err := ContractSchemaJSON(c)
	if err != nil {
		t.Fatalf("ContractSchemaJSON: %v", err)
	}
	if !strings.Contains(string(raw), `"pdp"`) || !strings.Contains(string(raw), `"Name"`) {
		t.Fatalf("unexpected schema JSON: %s", raw)
	}

	prompt := BuildMasterPrompt(c, PromptOptions{
		Vibe:      "Warm Boutique Dessert",
		SlotNames: []string{"pdp"},
		Brand: BrandContext{
			BrandName:    "Ceylon Sweets",
			PrimaryColor: "#7c2d12",
			AccentColor:  "#d97706",
			Currency:     "LKR",
		},
	})
	for _, want := range []string{"Warm Boutique Dessert", "Ceylon Sweets", "pdp.html", "`.Name`", `id="pdp-img"`} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "landing.html") {
		t.Fatalf("expected only pdp slot in prompt, got landing.html too")
	}
}

func TestImportExportZip(t *testing.T) {
	st := newMemStore()
	ctx := context.Background()
	th, _ := st.CreateTheme(ctx, Theme{Name: "ZipTheme", DraftVersion: 1, Visibility: VisibilityPublic})
	eng := NewEngine(Config{Contract: testContract(), Store: st})

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w1, _ := zw.Create("templates/landing.html")
	_, _ = w1.Write([]byte(`<h1>Zip Landing {{.Name}}</h1>`))
	w2, _ := zw.Create("pdp.html")
	_, _ = w2.Write([]byte(`<div>Missing Hooks</div>`))
	w3, _ := zw.Create("unknown.html")
	_, _ = w3.Write([]byte(`ignored`))
	_ = zw.Close()

	res, err := ImportZip(ctx, eng, th.ID, buf.Bytes())
	if err != nil {
		t.Fatalf("ImportZip: %v", err)
	}
	if res.AllPassed {
		t.Fatalf("expected AllPassed=false due to missing pdp hooks")
	}
	if !res.ImportedSlots["landing"].Passed {
		t.Fatalf("expected landing to pass, got %+v", res.ImportedSlots["landing"])
	}
	if res.ImportedSlots["pdp"].Passed {
		t.Fatalf("expected pdp to fail hook check")
	}
	if len(res.SkippedFiles) != 1 || res.SkippedFiles[0] != "unknown.html" {
		t.Fatalf("expected unknown.html in SkippedFiles, got %v", res.SkippedFiles)
	}

	exported, err := ExportZip(ctx, eng, th.ID, 1)
	if err != nil || len(exported) == 0 {
		t.Fatalf("ExportZip failed: %v", err)
	}
}
