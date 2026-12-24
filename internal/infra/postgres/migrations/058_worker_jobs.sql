-- +goose Up
-- 058_worker_jobs.sql: marks the Nexus jobs an item's own worker asked for
-- (flow jobs run). They never move the item or change its fields. profile is
-- the Nexus profile such a job runs with. idempotency_key is the caller's key
-- of the request, and request_hash tells whether a repeat asks for the same.
ALTER TABLE nexus_jobs ADD COLUMN worker_run BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE nexus_jobs ADD COLUMN profile TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN idempotency_key TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN request_hash TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX idx_nexus_jobs_idempotency_key ON nexus_jobs (work_item_id, idempotency_key) WHERE idempotency_key <> '';

-- +goose Down
-- An older Flow would take these rows for jobs of a transition.
DELETE FROM nexus_jobs WHERE worker_run = TRUE;
DROP INDEX idx_nexus_jobs_idempotency_key;
ALTER TABLE nexus_jobs DROP COLUMN request_hash;
ALTER TABLE nexus_jobs DROP COLUMN idempotency_key;
ALTER TABLE nexus_jobs DROP COLUMN profile;
ALTER TABLE nexus_jobs DROP COLUMN worker_run;
