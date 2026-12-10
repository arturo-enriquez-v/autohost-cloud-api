-- Connectors and their variables belong to a user since 0064, which kept project_id and folder (unused) so
-- it could be rolled back. Drop them: their foreign keys go with them.
ALTER TABLE connectors DROP COLUMN IF EXISTS project_id;
ALTER TABLE connectors DROP COLUMN IF EXISTS folder;
ALTER TABLE connector_variables DROP COLUMN IF EXISTS project_id;
