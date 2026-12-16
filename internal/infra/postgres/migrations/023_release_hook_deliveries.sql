-- +goose Up
-- 023_release_hook_deliveries.sql: one row per release hook run, keyed by the
-- instance and the upstream event, so a release queues at most one update item.
CREATE TABLE release_hook_deliveries (
    instance_id TEXT NOT NULL,
    event_id    TEXT NOT NULL,
    tool        TEXT NOT NULL DEFAULT '',
    tag         TEXT NOT NULL DEFAULT '',
    status      TEXT NOT NULL,
    attempts    INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (instance_id, event_id)
);

-- +goose Down
DROP TABLE release_hook_deliveries;
