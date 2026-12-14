-- +goose Up
-- 010_ui_config.sql: opaque, client-owned UI configuration (JSON object
-- or NULL) on workflow templates and instances. Flow never interprets it.
ALTER TABLE workflow_templates ADD COLUMN ui_config TEXT;
ALTER TABLE workflow_instances ADD COLUMN ui_config TEXT;

-- +goose Down
ALTER TABLE workflow_instances DROP COLUMN ui_config;
ALTER TABLE workflow_templates DROP COLUMN ui_config;
