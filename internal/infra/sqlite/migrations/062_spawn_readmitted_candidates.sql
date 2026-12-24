-- +goose Up
-- 062_spawn_readmitted_candidates.sql: how many times a queued worker start took
-- a routing candidate back because it had quota again; they still count as failovers.
ALTER TABLE worker_spawn_queue ADD COLUMN readmitted_candidates INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE worker_spawn_queue DROP COLUMN readmitted_candidates;
