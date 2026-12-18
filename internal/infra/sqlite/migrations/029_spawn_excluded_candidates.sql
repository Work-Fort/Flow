-- +goose Up
-- 029_spawn_excluded_candidates.sql: routing candidates (JSON array of IDs)
-- that ran out of quota for a queued worker start.
ALTER TABLE worker_spawn_queue ADD COLUMN excluded_candidates TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE worker_spawn_queue DROP COLUMN excluded_candidates;
