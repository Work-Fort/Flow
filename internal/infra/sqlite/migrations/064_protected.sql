-- +goose Up
-- 064_protected.sql: only policy:super_admin may change a protected template or
-- instance.
ALTER TABLE workflow_templates ADD COLUMN protected BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE workflow_instances ADD COLUMN protected BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE workflow_instances DROP COLUMN protected;
ALTER TABLE workflow_templates DROP COLUMN protected;
