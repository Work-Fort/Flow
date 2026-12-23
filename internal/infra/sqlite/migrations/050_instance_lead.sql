-- +goose Up
-- 050_instance_lead.sql: the Hive agent that answers for an instance's gates
-- and reviews, and is woken when work waits there.
ALTER TABLE workflow_instances ADD COLUMN lead TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE workflow_instances DROP COLUMN lead;
