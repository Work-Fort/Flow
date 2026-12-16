-- +goose Up
-- 022_worker_logs.sql: the end of the log of an item's last worker, if that
-- worker ended normally. Logs of crashed workers are in the audit events, which
-- are kept; these are deleted some time after the item is closed.
CREATE TABLE worker_logs (
    work_item_id   TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    spawn_event_id TEXT NOT NULL,
    log_tail       TEXT NOT NULL,
    log_error      TEXT NOT NULL,
    saved_at       TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE worker_logs;
