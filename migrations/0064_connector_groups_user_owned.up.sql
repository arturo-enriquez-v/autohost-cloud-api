-- Connectors, their variables and the new groups belong to a user instead of a project. A group is a set
-- of methods (connectors) of the same external API: its base URL, headers and credentials are shared by
-- them. Existing rows go to the owner of their project, and every folder becomes a group (without a base
-- URL, so its connectors keep their full URLs and credentials).
-- project_id and folder are kept (unused) so this can be rolled back; a later migration drops them.

CREATE TABLE IF NOT EXISTS connector_groups (
    id                UUID PRIMARY KEY,
    owner_id          UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name              TEXT NOT NULL,
    description       TEXT NOT NULL DEFAULT '',
    base_url          TEXT NOT NULL DEFAULT '',               -- '' = methods keep full URLs
    headers           JSONB NOT NULL DEFAULT '[]',
    auth              JSONB NOT NULL DEFAULT '{"type":"none"}',
    secret_ciphertext TEXT NOT NULL DEFAULT '',               -- encrypted with SECRETS_ENCRYPTION_KEY
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (owner_id, name)
);

-- Connectors -----------------------------------------------------------------------------------------
ALTER TABLE connectors ADD COLUMN IF NOT EXISTS owner_id UUID REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE connectors ADD COLUMN IF NOT EXISTS group_id UUID REFERENCES connector_groups(id) ON DELETE CASCADE;

UPDATE connectors c SET owner_id = p.user_id FROM projects p WHERE p.id = c.project_id AND c.owner_id IS NULL;
ALTER TABLE connectors ALTER COLUMN owner_id SET NOT NULL;

INSERT INTO connector_groups (id, owner_id, name)
SELECT DISTINCT ON (owner_id, left(folder, 100)) gen_random_uuid(), owner_id, left(folder, 100)
FROM connectors WHERE folder <> ''
ON CONFLICT (owner_id, name) DO NOTHING;

UPDATE connectors c SET group_id = g.id
FROM connector_groups g
WHERE c.folder <> '' AND c.group_id IS NULL AND g.owner_id = c.owner_id AND g.name = left(c.folder, 100);

-- Names were unique per project; now per owner and group. Duplicates get the start of their id.
UPDATE connectors c SET name = left(d.name, 89) || ' (' || left(d.id::text, 8) || ')'
FROM (
    SELECT id, name, row_number() OVER (
        PARTITION BY owner_id, group_id, name ORDER BY created_at, id) AS rn
    FROM connectors
) d
WHERE d.id = c.id AND d.rn > 1;

ALTER TABLE connectors DROP CONSTRAINT IF EXISTS connectors_project_id_name_key;
ALTER TABLE connectors ALTER COLUMN project_id DROP NOT NULL;
-- Deleting the old project must not delete the connectors any more.
ALTER TABLE connectors DROP CONSTRAINT IF EXISTS connectors_project_id_fkey;
ALTER TABLE connectors ADD CONSTRAINT connectors_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_connectors_owner_group_name
    ON connectors (owner_id, COALESCE(group_id, '00000000-0000-0000-0000-000000000000'::uuid), name);
CREATE INDEX IF NOT EXISTS idx_connectors_group ON connectors (group_id);

-- Variables ------------------------------------------------------------------------------------------
ALTER TABLE connector_variables ADD COLUMN IF NOT EXISTS owner_id UUID REFERENCES users(id) ON DELETE CASCADE;

UPDATE connector_variables v SET owner_id = p.user_id
FROM projects p WHERE p.id = v.project_id AND v.owner_id IS NULL;
ALTER TABLE connector_variables ALTER COLUMN owner_id SET NOT NULL;

-- Names were unique per project; now per owner. A duplicate gets a suffix and the connectors of its
-- project that use it are rewritten to the new name.
DO $$
DECLARE
    d RECORD;
    new_name TEXT;
    pattern TEXT;
BEGIN
    FOR d IN
        SELECT id, project_id, name FROM (
            SELECT id, project_id, name, row_number() OVER (
                PARTITION BY owner_id, name ORDER BY created_at, id) AS rn
            FROM connector_variables
        ) x WHERE rn > 1
    LOOP
        new_name := left(d.name, 57) || '_' || left(replace(d.id::text, '-', ''), 6);
        pattern := '\{\{\s*vars\.' || d.name || '\s*\}\}';
        UPDATE connector_variables SET name = new_name WHERE id = d.id;
        UPDATE connectors SET
            url = regexp_replace(url, pattern, '{{vars.' || new_name || '}}', 'g'),
            body = regexp_replace(body, pattern, '{{vars.' || new_name || '}}', 'g'),
            headers = regexp_replace(headers::text, pattern, '{{vars.' || new_name || '}}', 'g')::jsonb
        WHERE project_id = d.project_id;
    END LOOP;
END $$;

ALTER TABLE connector_variables DROP CONSTRAINT IF EXISTS connector_variables_project_id_name_key;
ALTER TABLE connector_variables ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE connector_variables DROP CONSTRAINT IF EXISTS connector_variables_project_id_fkey;
ALTER TABLE connector_variables ADD CONSTRAINT connector_variables_project_id_fkey
    FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE SET NULL;

CREATE UNIQUE INDEX IF NOT EXISTS uq_connector_variables_owner_name ON connector_variables (owner_id, name);
