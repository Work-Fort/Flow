-- +goose Up
-- 012_worker_spawn_queue.sql: worker starts waiting for a free VM slot.
CREATE TABLE worker_spawn_queue (
    work_item_id  TEXT PRIMARY KEY,
    instance_id   TEXT NOT NULL,
    nodes         TEXT NOT NULL DEFAULT '[]',
    token         TEXT NOT NULL,
    queued_at     TIMESTAMPTZ NOT NULL,
    attempts      INTEGER NOT NULL DEFAULT 0,
    last_error    TEXT NOT NULL DEFAULT '',
    next_retry_at TIMESTAMPTZ NOT NULL,
    notified      BOOLEAN NOT NULL DEFAULT FALSE
);

-- +goose Down
DROP TABLE worker_spawn_queue;
