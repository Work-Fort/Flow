-- +goose Up
-- 086_worker_timeout.sql: how long a run of a worker may take joins the runtime
-- settings, in seconds (a uint32; 0 is unlimited).
ALTER TABLE runtime_settings ADD COLUMN worker_timeout_seconds INTEGER NOT NULL DEFAULT 7200;
-- like nexus_initialized, for the setting above: a database from before it imports
-- the flag once
ALTER TABLE runtime_settings ADD COLUMN worker_timeout_seeded BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE runtime_settings DROP COLUMN worker_timeout_seeded;
ALTER TABLE runtime_settings DROP COLUMN worker_timeout_seconds;
