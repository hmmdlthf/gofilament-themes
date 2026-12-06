package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
	themespg "github.com/hmmdlthf/gofilament-themes/store/postgres"
)

type memOAuthStore struct {
	clients map[string]*themespg.OAuthClient
	codes   map[string]themespg.OAuthAuthCode
	refresh map[string]string
}

func newMemOAuthStore() *memOAuthStore {
	return &memOAuthStore{
		clients: map[string]*themespg.OAuthClient{},
		codes:   map[string]themespg.OAuthAuthCode{},
		refresh: map[string]string{},
	}
}

func (m *memOAuthStore) RegisterOAuthClient(_ context.Context, tid *string, name string, redirs []string) (*themespg.OAuthClient, error) {
	c := &themespg.OAuthClient{
		ClientID:                "mcp_cli_test1",
		TenantID:                tid,
		ClientName:              name,
		RedirectURIs:            redirs,
		GrantTypes:              []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethod: "none",
	}
	m.clients[c.ClientID] = c
	return c, nil
}
func (m *memOAuthStore) GetOAuthClient(_ context.Context, id string) (*themespg.OAuthClient, error) {
	c, ok := m.clients[id]
	if !ok {
		return nil, themes.ErrNotFound
	}
	return c, nil
}
func (m *memOAuthStore) CreateAuthCode(_ context.Context, code themespg.OAuthAuthCode) (string, error) {
	m.codes["mcp_code_123"] = code
	return "mcp_code_123", nil
}
func (m *memOAuthStore) ConsumeAuthCode(_ context.Context, raw string) (*themespg.OAuthAuthCode, error) {
	c, ok := m.codes[raw]
	if !ok {
		return nil, themes.ErrNotFound
	}
	delete(m.codes, raw)
	return &c, nil
}
func (m *memOAuthStore) IssueOAuthTokens(_ context.Context, tid, _, scope string, _ time.Duration) (string, string, error) {
	m.refresh["gtmcp_rt_1"] = tid
	return "gtmcp_acc_1", "gtmcp_rt_1", nil
}
func (m *memOAuthStore) RotateOAuthRefreshToken(_ context.Context, raw string, _ time.Duration) (string, string, string, error) {
	if _, ok := m.refresh[raw]; !ok {
		return "", "", "", themes.ErrNotFound
	}
	return "gtmcp_acc_2", "gtmcp_rt_2", "themes:read themes:write", nil
}

func TestOAuth21PKCEAndDCRFlow(t *testing.T) {
	st := newMemOAuthStore()
	srv := NewServer(Config{
		Store: st,
		ResolveTenant: func(*http.Request) (TenantInfo, bool) {
			return TenantInfo{TenantID: "tenant-1", StoreName: "Ace IT"}, true
		},
		SessionFn: func(*http.Request) (SessionInfo, bool) {
			return SessionInfo{UserID: "user-1", Name: "Admin"}, true
		},
	})

	// 1. Metadata
	recMeta := httptest.NewRecorder()
	srv.HandleAuthServerMetadata(recMeta, httptest.NewRequest(http.MethodGet, "https://ace-it.gopos.test/.well-known/oauth-authorization-server", nil))
	if recMeta.Code != http.StatusOK || !strings.Contains(recMeta.Body.String(), "/oauth/mcp/token") {
		t.Fatalf("metadata failed: %d %s", recMeta.Code, recMeta.Body.String())
	}

	// 2. DCR
	recReg := httptest.NewRecorder()
	srv.HandleRegister(recReg, httptest.NewRequest(http.MethodPost, "/oauth/mcp/register", strings.NewReader(`{"client_name":"Gemini","redirect_uris":["https://gemini.google.com/callback"]}`)))
	if recReg.Code != http.StatusCreated {
		t.Fatalf("DCR failed: %d %s", recReg.Code, recReg.Body.String())
	}

	// 3. PKCE S256 Authorize + Token Exchange
	verifier := "super-secret-pkce-verifier-1234567890"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	form := url.Values{
		"client_id":             {"mcp_cli_test1"},
		"redirect_uri":          {"https://gemini.google.com/callback"},
		"response_type":         {"code"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"xyz"},
		"decision":              {"allow"},
	}
	reqAuth := httptest.NewRequest(http.MethodPost, "/oauth/mcp/authorize", strings.NewReader(form.Encode()))
	reqAuth.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recAuth := httptest.NewRecorder()
	srv.HandleAuthorize(recAuth, reqAuth)
	if recAuth.Code != http.StatusFound || !strings.Contains(recAuth.Header().Get("Location"), "code=mcp_code_123") {
		t.Fatalf("authorize redirect failed: %d loc=%s", recAuth.Code, recAuth.Header().Get("Location"))
	}

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {"mcp_code_123"},
		"redirect_uri":  {"https://gemini.google.com/callback"},
		"client_id":     {"mcp_cli_test1"},
		"code_verifier": {verifier},
	}
	reqTok := httptest.NewRequest(http.MethodPost, "/oauth/mcp/token", strings.NewReader(tokForm.Encode()))
	reqTok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTok := httptest.NewRecorder()
	srv.HandleToken(recTok, reqTok)
	if recTok.Code != http.StatusOK {
		t.Fatalf("token exchange failed: %d %s", recTok.Code, recTok.Body.String())
	}
	var tokOut map[string]any
	_ = json.Unmarshal(recTok.Body.Bytes(), &tokOut)
	if tokOut["access_token"] != "gtmcp_acc_1" || tokOut["refresh_token"] != "gtmcp_rt_1" {
		t.Fatalf("unexpected token response: %+v", tokOut)
	}
}

func TestConsentAndMetadataUseBranding(t *testing.T) {
	st := newMemOAuthStore()
	_, _ = st.RegisterOAuthClient(context.Background(), nil, "Gemini", []string{"https://gemini.google.com/callback"})
	srv := NewServer(Config{
		Store: st,
		ResolveTenant: func(*http.Request) (TenantInfo, bool) {
			return TenantInfo{TenantID: "tenant-1", StoreName: "ace-it", Brand: themes.Branding{
				Name: "Ace IT Solutions", LogoURL: "https://cdn.test/logo.png", FaviconURL: "https://cdn.test/fav.ico",
				PrimaryColor: "#0EA5E9", AccentColor: "red;}body{x", WebsiteURL: "https://ace-it.test", PoweredBy: "Lanka Resellers",
			}}, true
		},
		LoginFn: func(*http.Request, string, string) (SessionInfo, error) { return SessionInfo{}, themes.ErrNotFound },
	})

	rec := httptest.NewRecorder()
	q := url.Values{"client_id": {"mcp_cli_test1"}, "redirect_uri": {"https://gemini.google.com/callback"}, "response_type": {"code"}, "code_challenge": {"abc"}, "code_challenge_method": {"S256"}}
	srv.HandleAuthorize(rec, httptest.NewRequest(http.MethodGet, "/oauth/mcp/authorize?"+q.Encode(), nil))
	page := rec.Body.String()
	for _, want := range []string{"<title>Authorize Gemini · Ace IT Solutions</title>", `src="https://cdn.test/logo.png"`, `href="https://cdn.test/fav.ico"`,
		"--primary:#0EA5E9", "--accent:#2563eb", "Powered by Lanka Resellers", "Ace IT Solutions staff account", `name="password"`} {
		if !strings.Contains(page, want) {
			t.Fatalf("consent page missing %q:\n%s", want, page)
		}
	}

	rec = httptest.NewRecorder()
	srv.HandleProtectedResourceMetadata(rec, httptest.NewRequest(http.MethodGet, "https://ace-it.test/.well-known/oauth-protected-resource", nil))
	var prm map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &prm)
	if prm["resource_name"] != "Ace IT Solutions Theme Builder" || prm["resource"] != "https://ace-it.test/mcp/themes" {
		t.Fatalf("protected resource metadata: %v", prm)
	}
	rec = httptest.NewRecorder()
	srv.HandleAuthServerMetadata(rec, httptest.NewRequest(http.MethodGet, "https://ace-it.test/.well-known/oauth-authorization-server", nil))
	if !strings.Contains(rec.Body.String(), `"service_name":"Ace IT Solutions"`) {
		t.Fatalf("auth server metadata: %s", rec.Body.String())
	}

	// No brand: the store name, no logo, default colour, no powered-by line.
	srv.cfg.ResolveTenant = func(*http.Request) (TenantInfo, bool) {
		return TenantInfo{TenantID: "t2", StoreName: "Plain Store"}, true
	}
	rec = httptest.NewRecorder()
	srv.HandleAuthorize(rec, httptest.NewRequest(http.MethodGet, "/oauth/mcp/authorize?"+q.Encode(), nil))
	page = rec.Body.String()
	if !strings.Contains(page, "Plain Store") || strings.Contains(page, "<img") || strings.Contains(page, "Powered by") || !strings.Contains(page, "--primary:#111827") {
		t.Fatalf("unbranded consent page:\n%s", page)
	}
}
