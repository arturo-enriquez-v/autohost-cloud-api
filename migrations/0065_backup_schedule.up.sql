-- Scheduled backups: when each enabled configuration runs next (computed from cron_expression, in UTC) and
-- when it last ran. NULL next_run_at on an enabled configuration is filled by the scheduler without running
-- it, so existing configurations start at their next scheduled time instead of all at once.
ALTER TABLE backup_configs ADD COLUMN IF NOT EXISTS next_run_at TIMESTAMPTZ;
ALTER TABLE backup_configs ADD COLUMN IF NOT EXISTS last_run_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS idx_backup_configs_due ON backup_configs (next_run_at) WHERE enabled;
CREATE INDEX IF NOT EXISTS idx_backup_records_config_status ON backup_records (backup_config_id, status);
