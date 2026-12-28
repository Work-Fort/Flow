-- +goose Up
-- 073_nexus_job_url.sql: the Nexus that a job was submitted to, one of
-- --nexus-jobs-url. Empty is the default one, as for every older job.
ALTER TABLE nexus_jobs ADD COLUMN nexus_url TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE nexus_jobs DROP COLUMN nexus_url;
