-- gofilament-themes OAuth 2.1 + PKCE + Dynamic Client Registration (DCR)

ALTER TABLE public.theme_mcp_tokens
    ADD COLUMN IF NOT EXISTS refresh_token_hash CHAR(64) UNIQUE,
    ADD COLUMN IF NOT EXISTS scope TEXT NOT NULL DEFAULT 'themes:read themes:write';

CREATE TABLE IF NOT EXISTS public.oauth_mcp_clients (
    client_id TEXT PRIMARY KEY,
    tenant_id UUID,
    client_name TEXT NOT NULL,
    redirect_uris JSONB NOT NULL DEFAULT '[]'::jsonb,
    grant_types JSONB NOT NULL DEFAULT '["authorization_code","refresh_token"]'::jsonb,
    token_endpoint_auth_method VARCHAR(32) NOT NULL DEFAULT 'none',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS public.oauth_mcp_codes (
    code_hash CHAR(64) PRIMARY KEY,
    tenant_id UUID NOT NULL,
    user_id TEXT NOT NULL,
    client_id TEXT NOT NULL REFERENCES public.oauth_mcp_clients(client_id) ON DELETE CASCADE,
    redirect_uri TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    code_challenge_method VARCHAR(10) NOT NULL DEFAULT 'S256',
    scope TEXT NOT NULL DEFAULT 'themes:read themes:write',
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ
);
