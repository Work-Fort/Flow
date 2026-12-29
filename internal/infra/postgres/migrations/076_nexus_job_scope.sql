-- +goose Up
-- 076_nexus_job_scope.sql: the Hive project and the attempt that a Nexus job was
-- submitted with. They never change. Jobs from before have neither, and none is
-- made up for them: their details can't be read through Flow.
ALTER TABLE nexus_jobs ADD COLUMN hive_project_id TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN attempt INTEGER NOT NULL DEFAULT 0;

-- Readers of a work item see only the progress and outcome of its jobs, so what
-- earlier versions copied into the items goes away. nexus_jobs still has it.
UPDATE work_items SET fields = (fields::jsonb - 'nexus_job_error' - 'nexus_job_url' - 'nexus_job_owner' - 'nexus_artifacts' - 'nexus_sink_receipt')::text
WHERE fields LIKE '{%"nexus_%';
UPDATE work_items SET fields = (fields::jsonb - 'last_hook_error')::text
WHERE fields LIKE '{%nexus submit_job%' AND fields::jsonb ->> 'last_hook_error' LIKE 'nexus submit_job%';
UPDATE external_links SET url = '' WHERE service_type = 'nexus_job';

-- +goose Down
ALTER TABLE nexus_jobs DROP COLUMN attempt;
ALTER TABLE nexus_jobs DROP COLUMN hive_project_id;
