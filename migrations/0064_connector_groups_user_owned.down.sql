-- Back to project-owned connectors. Rows created after the up migration have no project and are deleted;
-- groups are folded back into folders (renamed duplicates keep their new names).
DELETE FROM connectors WHERE project_id IS NULL;
DELETE FROM connector_variables WHERE project_id IS NULL;

UPDATE connectors c SET folder = g.name FROM connector_groups g WHERE g.id = c.group_id;

DROP INDEX IF EXISTS uq_connectors_owner_group_name;
DROP INDEX IF EXISTS idx_connectors_group;
DROP INDEX IF EXISTS uq_connector_variables_owner_name;

ALTER TABLE connectors DROP COLUMN IF EXISTS group_id;
ALTER TABLE connectors DROP COLUMN IF EXISTS owner_id;
ALTER TABLE connector_variables DROP COLUMN IF EXISTS owner_id;

ALTER TABLE connectors DROP CONSTRAINT IF EXISTS connectors_project_id_fkey;
ALTER TABLE connectors ADD CONSTRAINT connectors_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;
ALTER TABLE connectors ALTER COLUMN project_id SET NOT NULL;
ALTER TABLE connectors ADD CONSTRAINT connectors_project_id_name_key UNIQUE (project_id, name);

ALTER TABLE connector_variables DROP CONSTRAINT IF EXISTS connector_variables_project_id_fkey;
ALTER TABLE connector_variables ADD CONSTRAINT connector_variables_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;
ALTER TABLE connector_variables ALTER COLUMN project_id SET NOT NULL;
ALTER TABLE connector_variables ADD CONSTRAINT connector_variables_project_id_name_key UNIQUE (project_id, name);

DROP TABLE IF EXISTS connector_groups;
