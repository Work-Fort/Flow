-- +goose Up
-- 020_agent_provider_status.sql: whether a provider has rejected its API key.
-- keep_workspace leaves a work item's workspace for its next worker.
ALTER TABLE agent_providers ADD COLUMN status TEXT NOT NULL DEFAULT 'ready';
ALTER TABLE agent_providers ADD COLUMN status_changed_at DATETIME NOT NULL DEFAULT '1970-01-01 00:00:00';
UPDATE agent_providers SET status_changed_at = created_at;

ALTER TABLE worker_spawn_queue ADD COLUMN keep_workspace BOOLEAN NOT NULL DEFAULT 0;
ALTER TABLE worker_teardowns ADD COLUMN keep_workspace BOOLEAN NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE worker_teardowns DROP COLUMN keep_workspace;
ALTER TABLE worker_spawn_queue DROP COLUMN keep_workspace;
ALTER TABLE agent_providers DROP COLUMN status_changed_at;
ALTER TABLE agent_providers DROP COLUMN status;
