-- +goose Up
-- 009_worker_teardowns.sql: outstanding ephemeral worker teardowns.
CREATE TABLE worker_teardowns (
    work_item_id  TEXT PRIMARY KEY,
    instance_id   TEXT NOT NULL,
    node_url      TEXT NOT NULL DEFAULT '',
    token         TEXT NOT NULL,
    attempts      INTEGER NOT NULL DEFAULT 0,
    last_error    TEXT NOT NULL DEFAULT '',
    next_retry_at TIMESTAMPTZ NOT NULL,
    wedged        BOOLEAN NOT NULL DEFAULT FALSE
);

-- +goose Down
DROP TABLE worker_teardowns;
