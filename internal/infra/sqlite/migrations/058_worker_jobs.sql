-- +goose Up
-- 058_worker_jobs.sql: marks the Nexus jobs an item's own worker asked for
-- (flow jobs run). They never move the item or change its fields.
ALTER TABLE nexus_jobs ADD COLUMN worker_run BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
-- An older Flow would take these rows for jobs of a transition.
DELETE FROM nexus_jobs WHERE worker_run = TRUE;
ALTER TABLE nexus_jobs DROP COLUMN worker_run;
