-- Migration 0073: database replication groups. A group is a PostgreSQL container (the primary) and a
-- streaming replica of it on another node. The API sets it up with agent jobs (db.*) and follows it;
-- db_replication_jobs tells which group and step a job result belongs to.

CREATE TABLE IF NOT EXISTS db_replication_groups (
    id                  UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id             UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    engine              TEXT NOT NULL DEFAULT 'postgres' CHECK (engine IN ('postgres')),
    mode                TEXT NOT NULL CHECK (mode IN ('async', 'sync')),
    status              TEXT NOT NULL DEFAULT 'provisioning'
                        CHECK (status IN ('provisioning', 'streaming', 'lagging', 'broken', 'promoted', 'failed', 'removing')),
    step                TEXT NOT NULL DEFAULT 'checking'
                        CHECK (step IN ('', 'checking', 'preparing', 'copying')),
    primary_node_id     UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    primary_container   TEXT NOT NULL,
    replica_node_id     UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    replica_container   TEXT NOT NULL,
    publish_replica     BOOLEAN NOT NULL DEFAULT false,
    wal_keep_limit_mb   INTEGER NOT NULL,
    -- The replicator's password, sealed with SECRETS_ENCRYPTION_KEY.
    password_sealed     TEXT,
    -- What db.inspect and db.replica.check reported, until both arrive.
    inspect_result      JSONB,
    check_result        JSONB,
    image               TEXT,
    pg_version          TEXT,
    pgdata              TEXT,
    data_mount          TEXT,
    admin_user          TEXT,
    server_args         TEXT[] NOT NULL DEFAULT '{}',
    primary_host        TEXT,
    primary_port        TEXT,
    relay               TEXT,
    replica_port        TEXT,
    -- The latest db.replication.status of each side.
    primary_status      JSONB,
    replica_status      JSONB,
    lag_seconds         DOUBLE PRECISION,
    retained_bytes      BIGINT,
    failed_checks       INTEGER NOT NULL DEFAULT 0,
    last_checked_at     TIMESTAMPTZ,
    removal_done        INTEGER NOT NULL DEFAULT 0,
    warnings            TEXT[] NOT NULL DEFAULT '{}',
    error               TEXT,
    failed_job_id       UUID REFERENCES jobs(id) ON DELETE SET NULL,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_db_replication_groups_user ON db_replication_groups(user_id, created_at DESC);
-- A container is the primary of one group at a time.
CREATE UNIQUE INDEX IF NOT EXISTS idx_db_replication_groups_primary
    ON db_replication_groups(primary_node_id, primary_container)
    WHERE status NOT IN ('failed', 'promoted');

CREATE TABLE IF NOT EXISTS db_replication_jobs (
    job_id   UUID PRIMARY KEY REFERENCES jobs(id) ON DELETE CASCADE,
    group_id UUID NOT NULL REFERENCES db_replication_groups(id) ON DELETE CASCADE,
    kind     TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_db_replication_jobs_group ON db_replication_jobs(group_id);
