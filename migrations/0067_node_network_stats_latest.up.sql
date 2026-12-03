-- node_network_stats kept a snapshot per agent report (every 30 s) and nothing read or purged them: only
-- the latest one is used. Keep that one per node and update it in place from now on.
DELETE FROM node_network_stats s
USING (
    SELECT id, row_number() OVER (PARTITION BY node_id ORDER BY collected_at DESC, id) AS rn
    FROM node_network_stats
) ranked
WHERE s.id = ranked.id AND ranked.rn > 1;

DROP INDEX IF EXISTS idx_node_network_stats_node_collected;
CREATE UNIQUE INDEX IF NOT EXISTS idx_node_network_stats_node ON node_network_stats (node_id);
