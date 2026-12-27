-- +goose Up
-- 072_worker_run_attribution.sql: the project and team that a worker run was
-- started for, which a later move of its instance does not change, and the run
-- ID that a requested worker start has allocated. Empty in older rows: what the
-- instance belonged to back then is not known.
ALTER TABLE worker_runs ADD COLUMN project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_runs ADD COLUMN team_id TEXT NOT NULL DEFAULT '';
ALTER TABLE worker_spawn_queue ADD COLUMN run_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_spawn_queue DROP COLUMN run_id;
ALTER TABLE worker_runs DROP COLUMN team_id;
ALTER TABLE worker_runs DROP COLUMN project_id;
