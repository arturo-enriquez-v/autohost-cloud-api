-- When a job was handed to the node's agent. On reconnect, pending jobs that were never sent are sent;
-- the ones sent on a previous connection lost their result (the agent cancels them with the stream) and
-- are marked as failed.
ALTER TABLE jobs ADD COLUMN IF NOT EXISTS dispatched_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_jobs_node_pending ON jobs (node_id, created_at) WHERE status = 'pending';

-- Jobs already pending were most likely sent: treat them as such, so they fail on the next reconnect
-- instead of running again. App installs were always re-sent on reconnect and still are.
UPDATE jobs SET dispatched_at = created_at
WHERE status = 'pending' AND dispatched_at IS NULL AND command_type <> 'install_app';
