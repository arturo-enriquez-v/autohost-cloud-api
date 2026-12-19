-- Whether a failed scheduled backup is sent to the node's Telegram chat and by email. On by default, as
-- before this column existed. The alert event (Alerts page, bell) is recorded either way.
ALTER TABLE node_alerts ADD COLUMN IF NOT EXISTS alert_on_backup_failure BOOLEAN NOT NULL DEFAULT TRUE;
