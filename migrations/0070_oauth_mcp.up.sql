-- Migration 0070: OAuth 2.1 authorization server for MCP clients (claude.ai, Claude Desktop). Clients
-- register themselves (RFC 7591) and get a public client_id; the user approves them in the panel; the
-- grant is an api_tokens row linked to the client, whose access token (ahp_...) is short-lived and
-- renewed with a rotating refresh token. Only hashes of codes and tokens are stored.

CREATE TABLE IF NOT EXISTS oauth_clients (
    id            TEXT PRIMARY KEY,
    client_name   TEXT NOT NULL,
    redirect_uris TEXT[] NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS oauth_authorization_codes (
    code_hash      TEXT PRIMARY KEY,
    client_id      TEXT NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
    user_id        UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    redirect_uri   TEXT NOT NULL,
    code_challenge TEXT NOT NULL,
    scope          TEXT NOT NULL CHECK (scope IN ('read', 'write', 'custom')),
    permissions    TEXT[] NOT NULL DEFAULT '{}',
    resource       TEXT NOT NULL DEFAULT '',
    expires_at     TIMESTAMPTZ NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_oauth_authorization_codes_expires_at ON oauth_authorization_codes(expires_at);

ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS oauth_client_id TEXT REFERENCES oauth_clients(id) ON DELETE CASCADE;
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS refresh_token_hash TEXT UNIQUE;
ALTER TABLE api_tokens ADD COLUMN IF NOT EXISTS refresh_expires_at TIMESTAMPTZ;
