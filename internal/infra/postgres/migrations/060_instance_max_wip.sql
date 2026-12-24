-- +goose Up
-- 060_instance_max_wip.sql: how many items of an instance may be active (past
-- the first step, not at a final one) at once; 0 is no limit.
ALTER TABLE workflow_instances ADD COLUMN max_wip INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE workflow_instances DROP COLUMN max_wip;
