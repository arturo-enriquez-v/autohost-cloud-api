-- Plans with per-user resource limits (hosted edition). A NULL limit is unlimited, 0 allows none. Users
-- without a plan, and admins, have no limits; no plan is created here, so existing servers are unchanged.
CREATE TABLE IF NOT EXISTS plans (
    id                         TEXT PRIMARY KEY CHECK (id ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
    name                       TEXT NOT NULL,
    description                TEXT NOT NULL DEFAULT '',
    is_default                 BOOLEAN NOT NULL DEFAULT false,
    max_nodes                  BIGINT CHECK (max_nodes >= 0),
    max_scheduled_tasks        BIGINT CHECK (max_scheduled_tasks >= 0),
    max_service_monitors       BIGINT CHECK (max_service_monitors >= 0),
    max_file_shares            BIGINT CHECK (max_file_shares >= 0),
    max_backup_storage_bytes   BIGINT CHECK (max_backup_storage_bytes >= 0),
    max_ai_diagnostics_month   BIGINT CHECK (max_ai_diagnostics_month >= 0),
    max_assistant_messages_day BIGINT CHECK (max_assistant_messages_day >= 0),
    created_at                 TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at                 TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- At most one default plan: the one new accounts get.
CREATE UNIQUE INDEX IF NOT EXISTS plans_single_default ON plans (is_default) WHERE is_default;

ALTER TABLE users ADD COLUMN IF NOT EXISTS plan_id TEXT REFERENCES plans(id) ON DELETE RESTRICT;
CREATE INDEX IF NOT EXISTS idx_users_plan ON users(plan_id);

-- New accounts (sign-up, Google, created by an admin) get the default plan, whatever path creates them.
CREATE OR REPLACE FUNCTION users_assign_default_plan() RETURNS trigger AS $$
BEGIN
    IF NEW.plan_id IS NULL THEN
        SELECT id INTO NEW.plan_id FROM plans WHERE is_default;
    END IF;
    RETURN NEW;
END
$$ LANGUAGE plpgsql;
CREATE OR REPLACE TRIGGER users_assign_default_plan BEFORE INSERT ON users
    FOR EACH ROW EXECUTE FUNCTION users_assign_default_plan();

-- Metered use that counts against a plan (AI diagnostics, assistant messages). Rows are never deleted by
-- the user, so deleting a diagnostic does not give the quota back.
CREATE TABLE IF NOT EXISTS usage_events (
    id         BIGSERIAL PRIMARY KEY,
    user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_usage_events_user_kind ON usage_events(user_id, kind, created_at);
