-- Cloudflare Tunnel run by a node's agent with the user's own Cloudflare account (cert.pem stays on the node).
-- node_cloudflare_tunnels keeps the last status the agent reported; node_cloudflare_routes the hostnames the
-- API asks the node to publish, each on a local port of the node.

CREATE TABLE IF NOT EXISTS node_cloudflare_tunnels (
    node_id      UUID PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
    -- JSON status from the agent's cloudflare.* jobs (authenticated, zone, running, login_url, logs...).
    status       JSONB NOT NULL DEFAULT '{}'::jsonb,
    -- Error of the last command that failed, '' after one that succeeded.
    last_error   TEXT NOT NULL DEFAULT '',
    reported_at  TIMESTAMPTZ,
    -- When a status was last asked for, to ask at most every few seconds.
    requested_at TIMESTAMPTZ,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS node_cloudflare_routes (
    node_id        UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    hostname       TEXT NOT NULL,
    port           INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    container_name TEXT NOT NULL DEFAULT '',
    created_by     UUID REFERENCES users(id) ON DELETE SET NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (node_id, hostname)
);
