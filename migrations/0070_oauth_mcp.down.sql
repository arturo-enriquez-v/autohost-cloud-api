ALTER TABLE api_tokens DROP COLUMN IF EXISTS refresh_expires_at;
ALTER TABLE api_tokens DROP COLUMN IF EXISTS refresh_token_hash;
DELETE FROM api_tokens WHERE oauth_client_id IS NOT NULL;
ALTER TABLE api_tokens DROP COLUMN IF EXISTS oauth_client_id;
DROP TABLE IF EXISTS oauth_authorization_codes;
DROP TABLE IF EXISTS oauth_clients;
