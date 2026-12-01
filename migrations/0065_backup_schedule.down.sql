DROP INDEX IF EXISTS idx_backup_records_config_status;
DROP INDEX IF EXISTS idx_backup_configs_due;
ALTER TABLE backup_configs DROP COLUMN IF EXISTS last_run_at;
ALTER TABLE backup_configs DROP COLUMN IF EXISTS next_run_at;
