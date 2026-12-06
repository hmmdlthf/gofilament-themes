package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// OAuthClient represents a dynamically registered MCP OAuth 2.1 client.
type OAuthClient struct {
	ClientID                string    `json:"client_id"`
	TenantID                *string   `json:"tenant_id,omitempty"`
	ClientName              string    `json:"client_name"`
	RedirectURIs            []string  `json:"redirect_uris"`
	GrantTypes              []string  `json:"grant_types"`
	TokenEndpointAuthMethod string    `json:"token_endpoint_auth_method"`
	CreatedAt               time.Time `json:"created_at"`
}

// OAuthAuthCode represents a short-lived authorization code record.
type OAuthAuthCode struct {
	TenantID            string
	UserID              string
	ClientID            string
	RedirectURI         string
	CodeChallenge       string
	CodeChallengeMethod string
	Scope               string
	ExpiresAt           time.Time
}

// RegisterOAuthClient stores a dynamically registered OAuth 2.1 client.
func (s *Store) RegisterOAuthClient(ctx context.Context, tenantID *string, clientName string, redirectURIs []string) (*OAuthClient, error) {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	clientID := "mcp_cli_" + hex.EncodeToString(buf)
	if clientName == "" {
		clientName = "MCP Client"
	}
	grantTypes := []string{"authorization_code", "refresh_token"}
	redirJSON, _ := json.Marshal(redirectURIs)
	grantJSON, _ := json.Marshal(grantTypes)

	var out OAuthClient
	var tid sql.NullString
	var rRaw, gRaw []byte
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO public.oauth_mcp_clients (
			client_id, tenant_id, client_name, redirect_uris, grant_types, token_endpoint_auth_method, created_at
		) VALUES ($1, $2::uuid, $3, $4::jsonb, $5::jsonb, 'none', NOW())
		RETURNING client_id, tenant_id::text, client_name, redirect_uris, grant_types, token_endpoint_auth_method, created_at`,
		clientID, tenantID, clientName, string(redirJSON), string(grantJSON),
	).Scan(&out.ClientID, &tid, &out.ClientName, &rRaw, &gRaw, &out.TokenEndpointAuthMethod, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	if tid.Valid {
		out.TenantID = &tid.String
	}
	_ = json.Unmarshal(rRaw, &out.RedirectURIs)
	_ = json.Unmarshal(gRaw, &out.GrantTypes)
	return &out, nil
}

// GetOAuthClient loads an OAuth 2.1 client by client_id.
func (s *Store) GetOAuthClient(ctx context.Context, clientID string) (*OAuthClient, error) {
	var out OAuthClient
	var tid sql.NullString
	var rRaw, gRaw []byte
	err := s.db.QueryRowContext(ctx, `
		SELECT client_id, tenant_id::text, client_name, redirect_uris, grant_types, token_endpoint_auth_method, created_at
		FROM public.oauth_mcp_clients
		WHERE client_id = $1`, clientID,
	).Scan(&out.ClientID, &tid, &out.ClientName, &rRaw, &gRaw, &out.TokenEndpointAuthMethod, &out.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if tid.Valid {
		out.TenantID = &tid.String
	}
	_ = json.Unmarshal(rRaw, &out.RedirectURIs)
	_ = json.Unmarshal(gRaw, &out.GrantTypes)
	return &out, nil
}

// CreateAuthCode issues a single-use 5-minute authorization code and stores its SHA-256 hash.
func (s *Store) CreateAuthCode(ctx context.Context, code OAuthAuthCode) (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	rawCode := "mcp_code_" + hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(rawCode))
	hashHex := hex.EncodeToString(sum[:])

	if code.CodeChallengeMethod == "" {
		code.CodeChallengeMethod = "S256"
	}
	if code.Scope == "" {
		code.Scope = "themes:read themes:write"
	}
	if code.ExpiresAt.IsZero() {
		code.ExpiresAt = time.Now().UTC().Add(5 * time.Minute)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO public.oauth_mcp_codes (
			code_hash, tenant_id, user_id, client_id, redirect_uri, code_challenge, code_challenge_method, scope, expires_at
		) VALUES ($1, $2::uuid, $3, $4, $5, $6, $7, $8, $9)`,
		hashHex, code.TenantID, code.UserID, code.ClientID, code.RedirectURI, code.CodeChallenge, code.CodeChallengeMethod, code.Scope, code.ExpiresAt,
	)
	if err != nil {
		return "", err
	}
	return rawCode, nil
}

// ConsumeAuthCode atomically marks a valid, unexpired authorization code as used and returns it.
func (s *Store) ConsumeAuthCode(ctx context.Context, rawCode string) (*OAuthAuthCode, error) {
	sum := sha256.Sum256([]byte(rawCode))
	hashHex := hex.EncodeToString(sum[:])

	var out OAuthAuthCode
	err := s.db.QueryRowContext(ctx, `
		UPDATE public.oauth_mcp_codes
		SET used_at = NOW()
		WHERE code_hash = $1 AND used_at IS NULL AND expires_at > NOW()
		RETURNING tenant_id::text, user_id, client_id, redirect_uri, code_challenge, code_challenge_method, scope, expires_at`,
		hashHex,
	).Scan(&out.TenantID, &out.UserID, &out.ClientID, &out.RedirectURI, &out.CodeChallenge, &out.CodeChallengeMethod, &out.Scope, &out.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, themes.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// IssueOAuthTokens mints a gtmcp_ access token + gtmcp_rt_ refresh token in theme_mcp_tokens.
func (s *Store) IssueOAuthTokens(ctx context.Context, tenantID, label, scope string, accessTTL time.Duration) (accessToken, refreshToken string, err error) {
	ab := make([]byte, 24)
	rb := make([]byte, 24)
	if _, err = rand.Read(ab); err != nil {
		return "", "", err
	}
	if _, err = rand.Read(rb); err != nil {
		return "", "", err
	}
	accessToken = "gtmcp_" + hex.EncodeToString(ab)
	refreshToken = "gtmcp_rt_" + hex.EncodeToString(rb)
	asum := sha256.Sum256([]byte(accessToken))
	rsum := sha256.Sum256([]byte(refreshToken))
	if scope == "" {
		scope = "themes:read themes:write"
	}
	if label == "" {
		label = "OAuth MCP Client"
	}
	var exp *time.Time
	if accessTTL > 0 {
		t := time.Now().UTC().Add(accessTTL)
		exp = &t
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO public.theme_mcp_tokens (tenant_id, name, token_hash, refresh_token_hash, scope, expires_at, created_at)
		VALUES ($1::uuid, $2, $3, $4, $5, $6, NOW())`,
		tenantID, label, hex.EncodeToString(asum[:]), hex.EncodeToString(rsum[:]), scope, exp,
	)
	if err != nil {
		return "", "", err
	}
	return accessToken, refreshToken, nil
}

// RotateOAuthRefreshToken verifies a refresh_token and mints a fresh access_token + refresh_token.
func (s *Store) RotateOAuthRefreshToken(ctx context.Context, rawRefresh string, accessTTL time.Duration) (accessToken, refreshToken, scope string, err error) {
	rsum := sha256.Sum256([]byte(rawRefresh))
	rHash := hex.EncodeToString(rsum[:])

	var id int64
	var tenantID, name string
	err = s.db.QueryRowContext(ctx, `
		SELECT id, tenant_id::text, name, scope
		FROM public.theme_mcp_tokens
		WHERE refresh_token_hash = $1`, rHash,
	).Scan(&id, &tenantID, &name, &scope)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", themes.ErrNotFound
	}
	if err != nil {
		return "", "", "", err
	}

	ab := make([]byte, 24)
	rb := make([]byte, 24)
	if _, err = rand.Read(ab); err != nil {
		return "", "", "", err
	}
	if _, err = rand.Read(rb); err != nil {
		return "", "", "", err
	}
	accessToken = "gtmcp_" + hex.EncodeToString(ab)
	refreshToken = "gtmcp_rt_" + hex.EncodeToString(rb)
	asum := sha256.Sum256([]byte(accessToken))
	newRsum := sha256.Sum256([]byte(refreshToken))
	exp := time.Now().UTC().Add(accessTTL)

	_, err = s.db.ExecContext(ctx, `
		UPDATE public.theme_mcp_tokens
		SET token_hash = $2, refresh_token_hash = $3, expires_at = $4, last_used_at = NOW()
		WHERE id = $1`,
		id, hex.EncodeToString(asum[:]), hex.EncodeToString(newRsum[:]), exp,
	)
	if err != nil {
		return "", "", "", err
	}
	return accessToken, refreshToken, scope, nil
}
