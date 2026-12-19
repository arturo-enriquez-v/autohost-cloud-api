-- Restores the columns as 0064 left them. folder is rebuilt from the connector's group; project_id cannot
-- be recovered and stays NULL, so rolling back 0064 after this deletes every connector and variable.
ALTER TABLE connectors ADD COLUMN IF NOT EXISTS project_id UUID;
ALTER TABLE connectors ADD COLUMN IF NOT EXISTS folder TEXT NOT NULL DEFAULT '';
ALTER TABLE connector_variables ADD COLUMN IF NOT EXISTS project_id UUID;

ALTER TABLE connectors DROP CONSTRAINT IF EXISTS connectors_project_id_fkey;
ALTER TABLE connectors ADD CONSTRAINT connectors_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL;
ALTER TABLE connector_variables DROP CONSTRAINT IF EXISTS connector_variables_project_id_fkey;
ALTER TABLE connector_variables ADD CONSTRAINT connector_variables_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL;

UPDATE connectors c SET folder = g.name FROM connector_groups g WHERE g.id = c.group_id;
