-- +goose Up
-- 023_object_keys.sql: a stable key for every object config files declare.
-- Steps and transitions already have one (unique per template). Existing rows
-- start with an empty key; the store fills them in from their names right
-- after migrating (see backfillKeys), adding a numeric suffix to names that
-- collide, so this migration never fails on existing data. An empty key is
-- never looked up, and the unique indexes ignore it.
ALTER TABLE projects ADD COLUMN key TEXT NOT NULL DEFAULT '';
ALTER TABLE vocabularies ADD COLUMN key TEXT NOT NULL DEFAULT '';
ALTER TABLE workflow_templates ADD COLUMN key TEXT NOT NULL DEFAULT '';
ALTER TABLE workflow_instances ADD COLUMN key TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX projects_key_idx ON projects(key) WHERE key <> '';
CREATE UNIQUE INDEX vocabularies_key_idx ON vocabularies(key) WHERE key <> '';
CREATE UNIQUE INDEX workflow_templates_key_idx ON workflow_templates(key) WHERE key <> '';
CREATE UNIQUE INDEX workflow_instances_key_idx ON workflow_instances(key) WHERE key <> '';

-- +goose Down
DROP INDEX workflow_instances_key_idx;
DROP INDEX workflow_templates_key_idx;
DROP INDEX vocabularies_key_idx;
DROP INDEX projects_key_idx;
ALTER TABLE workflow_instances DROP COLUMN key;
ALTER TABLE workflow_templates DROP COLUMN key;
ALTER TABLE vocabularies DROP COLUMN key;
ALTER TABLE projects DROP COLUMN key;
