DROP INDEX IF EXISTS idx_jobs_node_pending;
ALTER TABLE jobs DROP COLUMN IF EXISTS dispatched_at;
