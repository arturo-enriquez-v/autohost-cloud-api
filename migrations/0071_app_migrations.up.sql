-- Migration 0071: moving or cloning a compose app from one node to another. The API runs app.export on
-- the source node, copies the archive to the target node and runs app.import there; a row follows those
-- steps. Only one migration of an app may be in progress per source node and per target node.

CREATE TABLE IF NOT EXISTS app_migrations (
    id                 UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    app_name           TEXT NOT NULL,
    source_node_id     UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    target_node_id     UUID NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    mode               TEXT NOT NULL CHECK (mode IN ('clone', 'move')),
    status             TEXT NOT NULL DEFAULT 'exporting'
                       CHECK (status IN ('exporting', 'transferring', 'importing', 'completed', 'failed')),
    export_job_id      UUID REFERENCES jobs(id) ON DELETE SET NULL,
    import_job_id      UUID REFERENCES jobs(id) ON DELETE SET NULL,
    archive_rel_path   TEXT,
    archive_sha256     TEXT,
    archive_size_bytes BIGINT,
    warnings           TEXT[] NOT NULL DEFAULT '{}',
    error              TEXT,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at        TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_app_migrations_source ON app_migrations(source_node_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_migrations_target ON app_migrations(target_node_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_app_migrations_export_job ON app_migrations(export_job_id);
CREATE INDEX IF NOT EXISTS idx_app_migrations_import_job ON app_migrations(import_job_id);

CREATE UNIQUE INDEX IF NOT EXISTS uq_app_migrations_active_source ON app_migrations(source_node_id, app_name)
    WHERE status IN ('exporting', 'transferring', 'importing');
CREATE UNIQUE INDEX IF NOT EXISTS uq_app_migrations_active_target ON app_migrations(target_node_id, app_name)
    WHERE status IN ('exporting', 'transferring', 'importing');
