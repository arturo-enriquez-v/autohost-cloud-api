-- Features a plan unlocks (e.g. 'clusters'). A plan without a feature locks it; users without a plan, and
-- admins, have every feature the server offers.
ALTER TABLE plans ADD COLUMN IF NOT EXISTS features TEXT[] NOT NULL DEFAULT '{}';
