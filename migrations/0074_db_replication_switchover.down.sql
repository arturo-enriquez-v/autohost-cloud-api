-- A group caught switching is left broken: its nodes may be halfway.
UPDATE db_replication_groups SET status = 'broken', step = '' WHERE status = 'switching';
UPDATE db_replication_groups SET step = '' WHERE step IN ('stopping', 'promoting', 'following');

ALTER TABLE db_replication_groups DROP CONSTRAINT IF EXISTS db_replication_groups_status_check;
ALTER TABLE db_replication_groups ADD CONSTRAINT db_replication_groups_status_check
    CHECK (status IN ('provisioning', 'streaming', 'lagging', 'broken', 'promoted', 'failed', 'removing'));

ALTER TABLE db_replication_groups DROP CONSTRAINT IF EXISTS db_replication_groups_step_check;
ALTER TABLE db_replication_groups ADD CONSTRAINT db_replication_groups_step_check
    CHECK (step IN ('', 'checking', 'preparing', 'copying'));

ALTER TABLE db_replication_groups DROP COLUMN IF EXISTS switched;
