-- +goose Up
-- 038_spawn_sign_in_shares.sql: account folders (JSON array of share names)
-- whose account needs a sign-in, skipped by a queued worker start.
ALTER TABLE worker_spawn_queue ADD COLUMN sign_in_shares TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE worker_spawn_queue DROP COLUMN sign_in_shares;
