-- Migration 0074: switching a replication group's roles. While switching, the group's status is
-- 'switching' and its step tells how far it got; switched says the replica is now the user's original
-- container and the primary the copy.

ALTER TABLE db_replication_groups DROP CONSTRAINT IF EXISTS db_replication_groups_status_check;
ALTER TABLE db_replication_groups ADD CONSTRAINT db_replication_groups_status_check
    CHECK (status IN ('provisioning', 'streaming', 'lagging', 'broken', 'promoted', 'failed', 'removing', 'switching'));

ALTER TABLE db_replication_groups DROP CONSTRAINT IF EXISTS db_replication_groups_step_check;
ALTER TABLE db_replication_groups ADD CONSTRAINT db_replication_groups_step_check
    CHECK (step IN ('', 'checking', 'preparing', 'copying', 'stopping', 'promoting', 'following'));

ALTER TABLE db_replication_groups ADD COLUMN IF NOT EXISTS switched BOOLEAN NOT NULL DEFAULT false;
