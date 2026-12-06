package oauth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
	themespg "github.com/hmmdlthf/gofilament-themes/store/postgres"
)

// OAuthStore is the persistence interface required by the MCP OAuth 2.1 server.
type OAuthStore interface {
	RegisterOAuthClient(ctx context.Context, tenantID *string, clientName string, redirectURIs []string) (*themespg.OAuthClient, error)
	GetOAuthClient(ctx context.Context, clientID string) (*themespg.OAuthClient, error)
	CreateAuthCode(ctx context.Context, code themespg.OAuthAuthCode) (string, error)
	ConsumeAuthCode(ctx context.Context, rawCode string) (*themespg.OAuthAuthCode, error)
	IssueOAuthTokens(ctx context.Context, tenantID, label, scope string, accessTTL time.Duration) (accessToken, refreshToken string, err error)
	RotateOAuthRefreshToken(ctx context.Context, rawRefresh string, accessTTL time.Duration) (accessToken, refreshToken, scope string, err error)
}

// TenantInfo describes the storefront tenant for the incoming OAuth request.
type TenantInfo struct {
	TenantID  string
	StoreName string
	// Brand is how the consent screen and metadata present the store
	// (workspace, then partner, then platform branding). Brand.Name
	// defaults to StoreName.
	Brand themes.Branding
}

func (t TenantInfo) branding() themes.Branding {
	b := t.Brand
	if strings.TrimSpace(b.Name) == "" {
		b.Name = t.StoreName
	}
	if strings.TrimSpace(b.Name) == "" {
		b.Name = "Storefront"
	}
	return b
}

// tenant resolves the request's tenant, if any.
func (s *Server) tenant(r *http.Request) (TenantInfo, bool) {
	if s.cfg.ResolveTenant == nil {
		return TenantInfo{}, false
	}
	t, ok := s.cfg.ResolveTenant(r)
	return t, ok && t.TenantID != ""
}

// SessionInfo describes an already-authenticated staff user in the browser.
type SessionInfo struct {
	UserID string
	Name   string
}

// Config configures the MCP OAuth 2.1 + PKCE + DCR server.
type Config struct {
	Store         OAuthStore
	MCPPath       string // defaults to "/mcp/themes"
	AccessTTL     time.Duration
	ResolveTenant func(r *http.Request) (TenantInfo, bool)
	SessionFn     func(r *http.Request) (SessionInfo, bool)
	LoginFn       func(r *http.Request, email, password string) (SessionInfo, error)
}

// Server serves MCP OAuth 2.1 discovery, DCR, authorization/consent, and token exchange.
type Server struct {
	cfg Config
}

// NewServer creates an OAuth 2.1 Server.
func NewServer(cfg Config) *Server {
	if cfg.MCPPath == "" {
		cfg.MCPPath = "/mcp/themes"
	}
	if cfg.AccessTTL <= 0 {
		cfg.AccessTTL = time.Hour
	}
	return &Server{cfg: cfg}
}

// HandleProtectedResourceMetadata serves GET /.well-known/oauth-protected-resource.
func (s *Server) HandleProtectedResourceMetadata(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	meta := map[string]any{
		"resource":                 origin + s.cfg.MCPPath,
		"authorization_servers":    []string{origin},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{"themes:read", "themes:write"},
	}
	if t, ok := s.tenant(r); ok {
		b := t.branding()
		meta["resource_name"] = b.Name + " Theme Builder" // RFC 9728
		if b.WebsiteURL != "" {
			meta["resource_documentation"] = b.WebsiteURL
		}
		if icon := b.Icon(); icon != "" {
			meta["logo_uri"] = icon
		}
	}
	writeJSON(w, http.StatusOK, meta)
}

// HandleAuthServerMetadata serves GET /.well-known/oauth-authorization-server.
func (s *Server) HandleAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	origin := requestOrigin(r)
	meta := map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/mcp/authorize",
		"token_endpoint":                        origin + "/oauth/mcp/token",
		"registration_endpoint":                 origin + "/oauth/mcp/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"themes:read", "themes:write"},
	}
	if t, ok := s.tenant(r); ok {
		b := t.branding()
		meta["service_name"] = b.Name
		if b.WebsiteURL != "" {
			meta["service_documentation"] = b.WebsiteURL
		}
		if icon := b.Icon(); icon != "" {
			meta["logo_uri"] = icon
		}
	}
	writeJSON(w, http.StatusOK, meta)
}

// HandleRegister serves POST /oauth/mcp/register (RFC 7591 Dynamic Client Registration).
func (s *Server) HandleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri", "error_description": "redirect_uris required"})
		return
	}
	for _, ru := range req.RedirectURIs {
		if !validRedirectURI(ru) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
			return
		}
	}
	var tidPtr *string
	if s.cfg.ResolveTenant != nil {
		if ti, ok := s.cfg.ResolveTenant(r); ok && ti.TenantID != "" {
			tidPtr = &ti.TenantID
		}
	}
	cli, err := s.cfg.Store.RegisterOAuthClient(r.Context(), tidPtr, strings.TrimSpace(req.ClientName), req.RedirectURIs)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  cli.ClientID,
		"client_name":                cli.ClientName,
		"redirect_uris":              cli.RedirectURIs,
		"token_endpoint_auth_method": cli.TokenEndpointAuthMethod,
		"grant_types":                cli.GrantTypes,
		"response_types":             []string{"code"},
	})
}

// HandleAuthorize serves GET and POST /oauth/mcp/authorize.
func (s *Server) HandleAuthorize(w http.ResponseWriter, r *http.Request) {
	if s.cfg.ResolveTenant == nil {
		http.Error(w, "tenant resolver unavailable", http.StatusInternalServerError)
		return
	}
	tenant, ok := s.cfg.ResolveTenant(r)
	if !ok || tenant.TenantID == "" {
		http.Error(w, "unknown storefront tenant", http.StatusNotFound)
		return
	}

	q := r.URL.Query()
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope"} {
			if v := r.Form.Get(k); v != "" {
				q.Set(k, v)
			}
		}
	}

	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	responseType := strings.TrimSpace(q.Get("response_type"))
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	challengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))
	state := q.Get("state")
	scope := strings.TrimSpace(q.Get("scope"))
	if scope == "" {
		scope = "themes:read themes:write"
	}

	cli, err := s.cfg.Store.GetOAuthClient(r.Context(), clientID)
	if err != nil || !slices.Contains(cli.RedirectURIs, redirectURI) {
		http.Error(w, "invalid client_id or redirect_uri", http.StatusBadRequest)
		return
	}
	if responseType != "code" || codeChallenge == "" || (challengeMethod != "" && challengeMethod != "S256") {
		redirectError(w, r, redirectURI, state, "invalid_request")
		return
	}

	var sess SessionInfo
	loggedIn := false
	if s.cfg.SessionFn != nil {
		sess, loggedIn = s.cfg.SessionFn(r)
	}

	if r.Method == http.MethodPost {
		if r.Form.Get("decision") == "deny" {
			redirectError(w, r, redirectURI, state, "access_denied")
			return
		}
		if !loggedIn && s.cfg.LoginFn != nil {
			email := strings.TrimSpace(r.Form.Get("email"))
			pass := r.Form.Get("password")
			u, loginErr := s.cfg.LoginFn(r, email, pass)
			if loginErr != nil {
				s.renderConsent(w, consentView{
					Brand:         tenant.branding(),
					ClientName:    cli.ClientName,
					ClientID:      clientID,
					RedirectURI:   redirectURI,
					ResponseType:  responseType,
					CodeChallenge: codeChallenge,
					State:         state,
					Scope:         scope,
					NeedsLogin:    true,
					Error:         "Invalid email or password.",
				})
				return
			}
			sess = u
			loggedIn = true
		}
		if !loggedIn {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		code, err := s.cfg.Store.CreateAuthCode(r.Context(), themespg.OAuthAuthCode{
			TenantID:            tenant.TenantID,
			UserID:              sess.UserID,
			ClientID:            cli.ClientID,
			RedirectURI:         redirectURI,
			CodeChallenge:       codeChallenge,
			CodeChallengeMethod: "S256",
			Scope:               scope,
		})
		if err != nil {
			redirectError(w, r, redirectURI, state, "server_error")
			return
		}
		u, _ := url.Parse(redirectURI)
		params := u.Query()
		params.Set("code", code)
		if state != "" {
			params.Set("state", state)
		}
		u.RawQuery = params.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
		return
	}

	s.renderConsent(w, consentView{
		Brand:         tenant.branding(),
		ClientName:    cli.ClientName,
		ClientID:      clientID,
		RedirectURI:   redirectURI,
		ResponseType:  responseType,
		CodeChallenge: codeChallenge,
		State:         state,
		Scope:         scope,
		NeedsLogin:    !loggedIn,
	})
}

// HandleToken serves POST /oauth/mcp/token (authorization_code + PKCE S256, and refresh_token).
func (s *Server) HandleToken(w http.ResponseWriter, r *http.Request) {
	var grantType, code, redirectURI, clientID, codeVerifier, refreshTok string
	if strings.Contains(r.Header.Get("Content-Type"), "application/json") {
		var req struct {
			GrantType    string `json:"grant_type"`
			Code         string `json:"code"`
			RedirectURI  string `json:"redirect_uri"`
			ClientID     string `json:"client_id"`
			CodeVerifier string `json:"code_verifier"`
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req)
		grantType, code, redirectURI, clientID, codeVerifier, refreshTok =
			req.GrantType, req.Code, req.RedirectURI, req.ClientID, req.CodeVerifier, req.RefreshToken
	} else {
		_ = r.ParseForm()
		grantType = r.Form.Get("grant_type")
		code = r.Form.Get("code")
		redirectURI = r.Form.Get("redirect_uri")
		clientID = r.Form.Get("client_id")
		codeVerifier = r.Form.Get("code_verifier")
		refreshTok = r.Form.Get("refresh_token")
	}

	switch grantType {
	case "authorization_code":
		authCode, err := s.cfg.Store.ConsumeAuthCode(r.Context(), code)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "code invalid or expired"})
			return
		}
		if (clientID != "" && authCode.ClientID != clientID) || authCode.RedirectURI != redirectURI {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "client or redirect_uri mismatch"})
			return
		}
		if !verifyPKCES256(codeVerifier, authCode.CodeChallenge) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "PKCE verification failed"})
			return
		}
		label := "MCP OAuth (" + authCode.ClientID + ")"
		if cli, err := s.cfg.Store.GetOAuthClient(r.Context(), authCode.ClientID); err == nil && cli.ClientName != "" {
			label = cli.ClientName + " (OAuth)"
		}
		acc, ref, err := s.cfg.Store.IssueOAuthTokens(r.Context(), authCode.TenantID, label, authCode.Scope, s.cfg.AccessTTL)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  acc,
			"token_type":    "Bearer",
			"expires_in":    int(s.cfg.AccessTTL.Seconds()),
			"refresh_token": ref,
			"scope":         authCode.Scope,
		})

	case "refresh_token":
		acc, ref, scope, err := s.cfg.Store.RotateOAuthRefreshToken(r.Context(), refreshTok, s.cfg.AccessTTL)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  acc,
			"token_type":    "Bearer",
			"expires_in":    int(s.cfg.AccessTTL.Seconds()),
			"refresh_token": ref,
			"scope":         scope,
		})

	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func verifyPKCES256(verifier, challenge string) bool {
	if verifier == "" || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return hmac.Equal([]byte(computed), []byte(challenge))
}

func validRedirectURI(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	h := strings.ToLower(u.Hostname())
	return u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1")
}

func redirectError(w http.ResponseWriter, r *http.Request, redirectURI, state, errCode string) {
	u, err := url.Parse(redirectURI)
	if err != nil {
		http.Error(w, errCode, http.StatusBadRequest)
		return
	}
	q := u.Query()
	q.Set("error", errCode)
	if state != "" {
		q.Set("state", state)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

func requestOrigin(r *http.Request) string {
	scheme := "https"
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	} else if r.TLS == nil && (strings.HasPrefix(r.Host, "localhost") || strings.HasPrefix(r.Host, "127.0.0.1")) {
		scheme = "http"
	}
	return scheme + "://" + r.Host
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

type consentView struct {
	Brand         themes.Branding
	ClientName    string
	ClientID      string
	RedirectURI   string
	ResponseType  string
	CodeChallenge string
	State         string
	Scope         string
	NeedsLogin    bool
	Error         string
}

var reCSSColor = regexp.MustCompile(`^#(?:[0-9a-fA-F]{3}|[0-9a-fA-F]{4}|[0-9a-fA-F]{6}|[0-9a-fA-F]{8})$`)

// cssColor returns c when it is a plain hex colour, else def.
func cssColor(c, def string) string {
	if reCSSColor.MatchString(strings.TrimSpace(c)) {
		return strings.TrimSpace(c)
	}
	return def
}

// safeImage keeps http(s) and root-relative image URLs only.
func safeImage(u string) string {
	u = strings.TrimSpace(u)
	if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") || (strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "//")) {
		return u
	}
	return ""
}

type consentPage struct {
	consentView
	Primary, Accent, Logo, Favicon, Initial string
}

func (s *Server) renderConsent(w http.ResponseWriter, v consentView) {
	page := consentPage{
		consentView: v,
		Primary:     cssColor(v.Brand.PrimaryColor, "#111827"),
		Accent:      cssColor(v.Brand.AccentColor, "#2563eb"),
		Logo:        safeImage(v.Brand.LogoURL),
		Favicon:     safeImage(v.Brand.FaviconURL),
	}
	for _, r := range strings.TrimSpace(v.Brand.Name) {
		page.Initial = strings.ToUpper(string(r))
		break
	}
	if page.Logo == "" {
		page.Logo = safeImage(v.Brand.Icon())
	}
	if page.Favicon == "" {
		page.Favicon = safeImage(v.Brand.Icon())
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	_ = consentTmpl.Execute(w, page)
}

var consentTmpl = template.Must(template.New("mcp_consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>Authorize {{.ClientName}} · {{.Brand.Name}}</title>
{{if .Favicon}}<link rel="icon" href="{{.Favicon}}">{{end}}
<style>
  :root{--primary:{{.Primary}};--accent:{{.Accent}}}
  body{margin:0;min-height:100vh;display:grid;place-items:center;background:#f8fafc;color:#0f172a;font:15px/1.5 system-ui,-apple-system,sans-serif;padding:20px;box-sizing:border-box}
  .card{width:min(440px,100%);background:#fff;border:1px solid #e2e8f0;border-top:4px solid var(--primary);border-radius:16px;padding:28px;box-sizing:border-box;box-shadow:0 12px 30px -12px rgba(15,23,42,.15)}
  .brand{display:flex;align-items:center;gap:12px;margin-bottom:18px}
  .brand img{max-height:44px;max-width:180px;object-fit:contain}
  .brand .mark{width:44px;height:44px;border-radius:12px;background:var(--primary);color:#fff;display:grid;place-items:center;font-weight:700;font-size:1.2rem}
  .brand strong{font-size:1.05rem}
  h1{margin:0 0 8px;font-size:1.3rem}
  p{margin:0 0 18px;color:#475569}
  .err{background:#fef2f2;color:#b91c1c;border:1px solid #fecaca;padding:10px 12px;border-radius:10px;margin-bottom:14px;font-size:.9rem}
  label{display:block;font-size:.85rem;font-weight:600;margin:10px 0 4px}
  input[type=email],input[type=password]{width:100%;box-sizing:border-box;padding:10px 12px;border:1px solid #cbd5e1;border-radius:10px;font:inherit}
  input:focus{outline:2px solid var(--accent);outline-offset:1px}
  .actions{display:flex;gap:10px;margin-top:20px}
  button{flex:1;padding:11px 16px;border-radius:10px;border:none;font:600 .95rem inherit;cursor:pointer}
  .allow{background:var(--primary);color:#fff}
  .deny{background:#f1f5f9;color:#0f172a}
  .powered{margin:18px 0 0;text-align:center;font-size:.8rem;color:#94a3b8}
</style>
</head>
<body>
  <div class="card">
    <div class="brand">
      {{if .Logo}}<img src="{{.Logo}}" alt="{{.Brand.Name}}">{{else}}<span class="mark" aria-hidden="true">{{.Initial}}</span>{{end}}
      <strong>{{.Brand.Name}}</strong>
    </div>
    <h1>Authorize {{.ClientName}}</h1>
    <p>Allow <strong>{{.ClientName}}</strong> to create, preview, and edit storefront themes for <strong>{{.Brand.Name}}</strong>?{{if .NeedsLogin}} Sign in with your {{.Brand.Name}} staff account.{{end}}</p>
    {{if .Error}}<div class="err">{{.Error}}</div>{{end}}
    <form method="POST" action="/oauth/mcp/authorize">
      <input type="hidden" name="client_id" value="{{.ClientID}}">
      <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
      <input type="hidden" name="response_type" value="{{.ResponseType}}">
      <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
      <input type="hidden" name="code_challenge_method" value="S256">
      <input type="hidden" name="state" value="{{.State}}">
      <input type="hidden" name="scope" value="{{.Scope}}">
      {{if .NeedsLogin}}
        <label for="email">Staff email</label>
        <input id="email" name="email" type="email" required autocomplete="email">
        <label for="password">Password</label>
        <input id="password" name="password" type="password" required autocomplete="current-password">
      {{end}}
      <div class="actions">
        <button type="submit" name="decision" value="deny" class="deny" formnovalidate>Deny</button>
        <button type="submit" name="decision" value="allow" class="allow">Allow access</button>
      </div>
    </form>
    {{if .Brand.PoweredBy}}<p class="powered">Powered by {{.Brand.PoweredBy}}</p>{{end}}
  </div>
</body>
</html>`))
