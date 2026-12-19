ALTER TABLE db_replication_jobs DROP COLUMN IF EXISTS endpoint_id;
DROP TABLE IF EXISTS db_replication_endpoints;
