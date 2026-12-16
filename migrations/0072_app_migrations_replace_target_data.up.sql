-- Migration 0072: an app migration may delete the data a previous install of the app left on the target
-- node (its volumes, the app itself gone) so the imported data takes its place.

ALTER TABLE app_migrations ADD COLUMN IF NOT EXISTS replace_target_data BOOLEAN NOT NULL DEFAULT false;
