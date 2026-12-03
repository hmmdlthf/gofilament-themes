package postgres

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	themes "github.com/hmmdlthf/gofilament-themes"
)

// MCPTokenRecord represents a scoped API token for theme MCP access.
type MCPTokenRecord struct {
	ID         int64      `json:"id"`
	TenantID   string     `json:"tenant_id"`
	Name       string     `json:"name"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// CreateMCPToken issues a new scoped Bearer token and persists only its SHA-256 hash.
func (s *Store) CreateMCPToken(ctx context.Context, tenantID, name string, expiresAt *time.Time) (rawToken string, rec *MCPTokenRecord, err error) {
	buf := make([]byte, 24)
	if _, err = rand.Read(buf); err != nil {
		return "", nil, err
	}
	rawToken = "gtmcp_" + hex.EncodeToString(buf)
	sum := sha256.Sum256([]byte(rawToken))
	hashHex := hex.EncodeToString(sum[:])

	var out MCPTokenRecord
	var lastUsed, exp sql.NullTime
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO public.theme_mcp_tokens (tenant_id, name, token_hash, expires_at, created_at)
		VALUES ($1::uuid, $2, $3, $4, NOW())
		RETURNING id, tenant_id::text, name, last_used_at, expires_at, created_at`,
		tenantID, name, hashHex, expiresAt,
	).Scan(&out.ID, &out.TenantID, &out.Name, &lastUsed, &exp, &out.CreatedAt)
	if err != nil {
		return "", nil, err
	}
	if lastUsed.Valid {
		out.LastUsedAt = &lastUsed.Time
	}
	if exp.Valid {
		out.ExpiresAt = &exp.Time
	}
	return rawToken, &out, nil
}

// ListMCPTokens returns all MCP tokens belonging to tenantID.
func (s *Store) ListMCPTokens(ctx context.Context, tenantID string) ([]MCPTokenRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, tenant_id::text, name, last_used_at, expires_at, created_at
		FROM public.theme_mcp_tokens
		WHERE tenant_id = $1::uuid
		ORDER BY id DESC`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MCPTokenRecord
	for rows.Next() {
		var r MCPTokenRecord
		var lastUsed, exp sql.NullTime
		if err := rows.Scan(&r.ID, &r.TenantID, &r.Name, &lastUsed, &exp, &r.CreatedAt); err != nil {
			return nil, err
		}
		if lastUsed.Valid {
			r.LastUsedAt = &lastUsed.Time
		}
		if exp.Valid {
			r.ExpiresAt = &exp.Time
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RevokeMCPToken deletes an MCP token belonging to tenantID.
func (s *Store) RevokeMCPToken(ctx context.Context, tenantID string, tokenID int64) error {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM public.theme_mcp_tokens WHERE id = $1 AND tenant_id = $2::uuid`,
		tokenID, tenantID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return themes.ErrNotFound
	}
	return nil
}

// AuthenticateMCPToken verifies a raw Bearer token and returns its tenantID.
func (s *Store) AuthenticateMCPToken(ctx context.Context, rawToken string) (string, error) {
	sum := sha256.Sum256([]byte(rawToken))
	hashHex := hex.EncodeToString(sum[:])

	var id int64
	var tenantID string
	var exp sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT id, tenant_id::text, expires_at
		FROM public.theme_mcp_tokens
		WHERE token_hash = $1`, hashHex,
	).Scan(&id, &tenantID, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", themes.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if exp.Valid && time.Now().UTC().After(exp.Time) {
		return "", themes.ErrNotFound
	}
	_, _ = s.db.ExecContext(ctx, "UPDATE public.theme_mcp_tokens SET last_used_at = NOW() WHERE id = $1", id)
	return tenantID, nil
}
