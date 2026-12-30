-- +goose Up
-- 079_worker_run_node.sql: the Nexus node that a worker run is on, one of
-- --nexus-urls. Empty in older rows, whose node is in their worker_spawned audit
-- event, and in runs whose worker was never started.
ALTER TABLE worker_runs ADD COLUMN node_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_runs DROP COLUMN node_url;
