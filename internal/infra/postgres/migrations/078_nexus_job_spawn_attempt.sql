-- +goose Up
-- 078_nexus_job_spawn_attempt.sql: the attempt of the worker that asked for a
-- Nexus job. Only that attempt may cancel it, so nobody can cancel the jobs from
-- before through Flow.
ALTER TABLE nexus_jobs ADD COLUMN spawn_attempt_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE nexus_jobs DROP COLUMN spawn_attempt_id;
