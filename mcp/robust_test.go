package mcp

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

type cardMock struct {
	Name  string
	Price float64
}

// newRobustServer: a contract like a real storefront slot (required hooks,
// struct mock data, a FuncMap) over the in-memory store.
func newRobustServer(t *testing.T, st themes.ThemeStore) *Server {
	t.Helper()
	items := make([]cardMock, 24)
	for i := range items {
		items[i] = cardMock{Name: "Product", Price: float64(i) * 9.5}
	}
	eng := themes.NewEngine(themes.Config{
		Store:         st,
		PreviewSecret: "s",
		Contract: themes.Contract{
			AppName: "Shop",
			Version: "v1",
			FuncMap: template.FuncMap{"money": func(v float64) string { return "$" + jsonNum(v) }},
			Slots: []themes.SlotSpec{{
				Name:          "catalog",
				MockData:      map[string]any{"Store": "Shop", "Items": items},
				RequiredHooks: []string{"/api/cart/items"},
				AllowJS:       true,
			}},
		},
	})
	srv := NewServer(eng, func(r *http.Request) (string, string, string, string, bool) {
		return "tenant-1", "", "AI", "https://shop.test", true
	})
	srv.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return srv
}

func jsonNum(v float64) string { b, _ := json.Marshal(v); return string(b) }

// fullSlot builds a realistic, large slot template (~120 KB).
func fullSlot() string {
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>{{.Store}}</title><style>`)
	for i := 0; i < 600; i++ {
		b.WriteString(".c" + strings.Repeat("x", i%7) + `{display:grid;grid-template-columns:repeat(auto-fill,minmax(220px,1fr));gap:16px;padding:12px}` + "\n")
	}
	b.WriteString(`</style></head><body><main>{{range .Items}}<article class="card"><h3>{{.Name}}</h3><p>{{money .Price}}</p>
<form method="post" action="/api/cart/items"><button type="submit">Add to cart</button></form></article>{{end}}</main>`)
	b.WriteString(`<script>document.querySelectorAll("form").forEach(function(f){f.addEventListener("submit",function(e){e.preventDefault();fetch(f.action,{method:"POST"})})});</script>`)
	for i := 0; i < 400; i++ {
		b.WriteString(`<section class="promo"><p>Free delivery on orders over 50. Returns within 30 days. Secure checkout.</p></section>` + "\n")
	}
	b.WriteString(`</body></html>`)
	return b.String()
}

func rpcBody(t *testing.T, id any, method string, params any) []byte {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type rpcOut struct {
	ID     json.RawMessage `json:"id"`
	Result struct {
		IsError bool `json:"isError"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error *rpcError `json:"error"`
}

// A remote client's tools/call theme_upsert_slot with a full-size slot,
// over a real HTTP round trip, answers promptly with a proper result.
func TestUpsertSlotFullSizeRoundTrip(t *testing.T) {
	st := newMCPMemStore()
	srv := newRobustServer(t, st)
	ts := httptest.NewServer(srv)
	defer ts.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	post := func(body []byte, hdr map[string]string) (*http.Response, rpcOut, time.Duration) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp/themes", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		start := time.Now()
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("request failed (client would hang): %v", err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		var out rpcOut
		_ = json.Unmarshal(raw, &out)
		return res, out, time.Since(start)
	}

	_, created, _ := post(rpcBody(t, 1, "tools/call", map[string]any{"name": "theme_create", "arguments": map[string]any{"name": "Gemini"}}), nil)
	if created.Result.IsError {
		t.Fatalf("theme_create: %+v", created)
	}

	html := fullSlot()
	if len(html) < 100_000 {
		t.Fatalf("slot too small for the test: %d", len(html))
	}
	body := rpcBody(t, "call-2", "tools/call", map[string]any{
		"name":      "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "catalog", "html_content": html},
		"_meta":     map[string]any{"progressToken": "p1"},
	})
	res, out, took := post(body, nil)
	if took > 2*time.Second {
		t.Fatalf("upsert took %s", took)
	}
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("status %d content-type %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	if string(out.ID) != `"call-2"` || out.Error != nil || out.Result.IsError || len(out.Result.Content) != 1 || out.Result.Content[0].Type != "text" {
		t.Fatalf("unexpected result: %+v", out)
	}
	if strings.Contains(out.Result.Content[0].Text, "grid-template-columns") || len(out.Result.Content[0].Text) > 2000 {
		t.Fatalf("result echoes the template (%d bytes)", len(out.Result.Content[0].Text))
	}
	if !strings.Contains(out.Result.Content[0].Text, `"validation_passed": true`) {
		t.Fatalf("result: %s", out.Result.Content[0].Text)
	}

	// The same request gzip-compressed still gets its own id back.
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	_, _ = zw.Write(body)
	_ = zw.Close()
	_, out, _ = post(zb.Bytes(), map[string]string{"Content-Encoding": "gzip"})
	if string(out.ID) != `"call-2"` || out.Result.IsError {
		t.Fatalf("gzip upsert: %+v", out)
	}

	// A failing slot is a readable tool error, not a protocol error or a hang.
	_, out, _ = post(rpcBody(t, 3, "tools/call", map[string]any{"name": "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "catalog", "html_content": "<div>{{.Missing</div>"}}), nil)
	if string(out.ID) != "3" || out.Error != nil || !out.Result.IsError || !strings.Contains(out.Result.Content[0].Text, "template syntax error") {
		t.Fatalf("invalid slot: %+v", out)
	}
	_, out, _ = post(rpcBody(t, 4, "tools/call", map[string]any{"name": "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "catalog", "html_content": "<div>{{.Store}}</div>"}}), nil)
	if !out.Result.IsError || !strings.Contains(out.Result.Content[0].Text, "/api/cart/items") || !strings.Contains(out.Result.Content[0].Text, "call theme_upsert_slot again") {
		t.Fatalf("missing hook: %+v", out)
	}
	_, out, _ = post(rpcBody(t, 5, "tools/call", map[string]any{"name": "theme_upsert_slot",
		"arguments": map[string]any{"theme_id": 1, "slot_name": "nope", "html_content": "x"}}), nil)
	if !out.Result.IsError || !strings.Contains(out.Result.Content[0].Text, "valid slots: catalog") {
		t.Fatalf("unknown slot: %+v", out)
	}

	// preview and publish complete the loop.
	_, out, _ = post(rpcBody(t, 6, "tools/call", map[string]any{"name": "theme_preview_url", "arguments": map[string]any{"theme_id": 1}}), nil)
	if out.Result.IsError || !strings.Contains(out.Result.Content[0].Text, "preview_theme=1") {
		t.Fatalf("preview: %+v", out)
	}
	_, out, _ = post(rpcBody(t, 7, "tools/call", map[string]any{"name": "theme_publish", "arguments": map[string]any{"theme_id": 1, "activate": true}}), nil)
	if out.Result.IsError {
		t.Fatalf("publish: %+v", out)
	}
	if inst, _ := st.GetInstall(context.Background(), "tenant-1"); inst == nil || inst.ThemeID != 1 {
		t.Fatalf("theme not activated: %+v", inst)
	}
}

func TestTransportEdgeCases(t *testing.T) {
	srv := newRobustServer(t, newMCPMemStore())
	srv.MaxRequestBytes = 1024
	do := func(body string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/mcp/themes", strings.NewReader(body))
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		return rec
	}

	// Batches are answered as arrays; notifications inside get nothing.
	rec := do(`[{"jsonrpc":"2.0","id":1,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/initialized"},{"jsonrpc":"2.0","id":"b","method":"tools/list"}]`, nil)
	var batch []rpcOut
	if err := json.Unmarshal(rec.Body.Bytes(), &batch); err != nil || len(batch) != 2 || string(batch[0].ID) != "1" || string(batch[1].ID) != `"b"` {
		t.Fatalf("batch: %d %s", rec.Code, rec.Body.String())
	}

	// Oversized bodies get a JSON-RPC error and 413, not a truncated parse.
	rec = do(`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"theme_upsert_slot","arguments":{"html_content":"`+strings.Repeat("x", 4096)+`"}}}`, nil)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "exceeds 1024 bytes") {
		t.Fatalf("oversize: %d %s", rec.Code, rec.Body.String())
	}

	// Malformed params still echo the id.
	rec = do(`{"jsonrpc":"2.0","id":42,"method":"tools/call","params":"oops"}`, nil)
	if !strings.Contains(rec.Body.String(), `"id":42`) || !strings.Contains(rec.Body.String(), "invalid params") {
		t.Fatalf("bad params: %s", rec.Body.String())
	}
	rec = do(`{"jsonrpc":"2.0","id":43,"method":"ping","params":[}`, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json: %d %s", rec.Code, rec.Body.String())
	}

	// GET has no SSE stream: 405 with Allow.
	req := httptest.NewRequest(http.MethodGet, "/mcp/themes", nil)
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "POST" {
		t.Fatalf("GET: %d %v", rec.Code, rec.Header())
	}

	// Unsupported encodings are refused clearly.
	rec = do(`{}`, map[string]string{"Content-Encoding": "br"})
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("br: %d", rec.Code)
	}
}

// stuckStore blocks on save until the context ends; panicStore panics.
type stuckStore struct{ *mcpMemStore }

func (s stuckStore) UpsertSlotTemplate(ctx context.Context, _ themes.ThemeTemplate) (*themes.ThemeTemplate, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type panicStore struct{ *mcpMemStore }

func (panicStore) UpsertSlotTemplate(context.Context, themes.ThemeTemplate) (*themes.ThemeTemplate, error) {
	var m map[string]int
	m["boom"] = 1 // runtime panic
	return nil, nil
}

func TestToolTimeoutAndPanicBecomeToolErrors(t *testing.T) {
	for name, st := range map[string]themes.ThemeStore{
		"timeout": stuckStore{newMCPMemStore()},
		"panic":   panicStore{newMCPMemStore()},
	} {
		srv := newRobustServer(t, st)
		srv.ToolTimeout = 200 * time.Millisecond
		call := func(id int, tool string, args map[string]any) rpcOut {
			req := httptest.NewRequest(http.MethodPost, "/mcp/themes", bytes.NewReader(rpcBody(t, id, "tools/call", map[string]any{"name": tool, "arguments": args})))
			rec := httptest.NewRecorder()
			start := time.Now()
			srv.ServeHTTP(rec, req)
			if time.Since(start) > 2*time.Second {
				t.Fatalf("%s: took %s", name, time.Since(start))
			}
			var out rpcOut
			_ = json.Unmarshal(rec.Body.Bytes(), &out)
			return out
		}
		call(1, "theme_create", map[string]any{"name": "T"})
		out := call(2, "theme_upsert_slot", map[string]any{"theme_id": 1, "slot_name": "catalog", "html_content": fullSlot()})
		if string(out.ID) != "2" || !out.Result.IsError || len(out.Result.Content) == 0 {
			t.Fatalf("%s: %+v", name, out)
		}
		want := map[string]string{"timeout": "did not finish within", "panic": "internal error"}[name]
		if !strings.Contains(out.Result.Content[0].Text, want) {
			t.Fatalf("%s: %s", name, out.Result.Content[0].Text)
		}
	}
}

func TestInitializeAndBrandUseBranding(t *testing.T) {
	srv := newRobustServer(t, newMCPMemStore())
	srv.Branding = func(r *http.Request, tenantID string) themes.Branding {
		return themes.Branding{Name: "Ace IT", IconURL: "https://cdn.test/icon.png", WebsiteURL: "https://ace-it.test", PrimaryColor: "#123456", Currency: "LKR"}
	}
	post := func(body string) string {
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp/themes", strings.NewReader(body)))
		return rec.Body.String()
	}
	out := post(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`)
	for _, want := range []string{`"name":"Ace IT"`, `"title":"Ace IT Theme Builder"`, `"icons":[{"src":"https://cdn.test/icon.png"}]`, `"websiteUrl":"https://ace-it.test"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("initialize missing %s: %s", want, out)
		}
	}
	out = post(`{"jsonrpc":"2.0","id":2,"method":"resources/read","params":{"uri":"themes://brand"}}`)
	if !strings.Contains(out, `\"brand_name\": \"Ace IT\"`) || !strings.Contains(out, "#123456") || !strings.Contains(out, "LKR") {
		t.Fatalf("brand resource: %s", out)
	}

	// Without a BrandingFunc the contract AppName is used.
	srv.Branding = nil
	if out = post(`{"jsonrpc":"2.0","id":3,"method":"initialize"}`); !strings.Contains(out, `"name":"Shop"`) {
		t.Fatalf("default name: %s", out)
	}
}
