-- +goose Up
-- 033_nexus_job_artifact_policy.sql: the artifact attach policy of a Nexus
-- job as resolved when it was submitted (JSON; '' for the defaults).
ALTER TABLE nexus_jobs ADD COLUMN artifact_policy TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE nexus_jobs DROP COLUMN artifact_policy;
