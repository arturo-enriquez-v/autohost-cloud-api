-- Migration 0075: access points of database clusters. Each is a proxy on a node that forwards to the
-- group's current primary; the API decides the target and applies it with db.proxy.apply. status, target
-- and paused are what the node last applied; last_job_id is the apply whose result counts.

CREATE TABLE IF NOT EXISTS db_replication_endpoints (
    id            UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    group_id      UUID NOT NULL REFERENCES db_replication_groups(id) ON DELETE CASCADE,
    node_id       UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    alias         TEXT NOT NULL,
    networks      TEXT[] NOT NULL DEFAULT '{}',
    publish_port  TEXT,
    status        TEXT NOT NULL DEFAULT 'applying' CHECK (status IN ('applying', 'ready', 'failed')),
    target        TEXT,
    paused        BOOLEAN NOT NULL DEFAULT false,
    last_job_id   UUID,
    error         TEXT,
    failed_job_id UUID REFERENCES jobs(id) ON DELETE SET NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- One proxy per cluster and node: the agent names it after the cluster.
CREATE UNIQUE INDEX IF NOT EXISTS idx_db_replication_endpoints_node ON db_replication_endpoints(group_id, node_id);

-- The access point a job belongs to, for db.proxy.* jobs.
ALTER TABLE db_replication_jobs ADD COLUMN IF NOT EXISTS endpoint_id UUID
    REFERENCES db_replication_endpoints(id) ON DELETE CASCADE;
