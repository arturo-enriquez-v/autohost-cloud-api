-- The deleted history cannot be restored.
DROP INDEX IF EXISTS idx_node_network_stats_node;
CREATE INDEX IF NOT EXISTS idx_node_network_stats_node_collected
    ON node_network_stats (node_id, collected_at DESC);
