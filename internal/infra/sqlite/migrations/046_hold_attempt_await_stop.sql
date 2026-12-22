-- +goose Up
-- 046_hold_attempt_await_stop.sql: a worker whose paused_unconfirmed hold was
-- released waits for Nexus to report its VM stopped before Flow starts it
-- again (a clean stop and a fresh launch, never a thaw).
ALTER TABLE hold_attempts ADD COLUMN await_stop BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE hold_attempts DROP COLUMN await_stop;
