DROP TABLE IF EXISTS usage_events;
DROP TRIGGER IF EXISTS users_assign_default_plan ON users;
DROP FUNCTION IF EXISTS users_assign_default_plan();
DROP INDEX IF EXISTS idx_users_plan;
ALTER TABLE users DROP COLUMN IF EXISTS plan_id;
DROP TABLE IF EXISTS plans;
