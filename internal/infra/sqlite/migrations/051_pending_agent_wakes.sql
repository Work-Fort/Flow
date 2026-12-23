-- +goose Up
-- 051_pending_agent_wakes.sql: wakes of sleeping agents that were refused and
-- are tried again. hold_since is when new workers began to wait for sleeping
-- agents, this one or others refused before it.
CREATE TABLE pending_agent_wakes (
    agent_id      TEXT PRIMARY KEY,
    id            TEXT NOT NULL,
    reason        TEXT NOT NULL DEFAULT '',
    channel       TEXT NOT NULL DEFAULT '',
    seq           INTEGER NOT NULL DEFAULT 0,
    message_id    INTEGER NOT NULL DEFAULT 0,
    requested_by  TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL DEFAULT '',
    last_error    TEXT NOT NULL DEFAULT '',
    failures      INTEGER NOT NULL DEFAULT 0,
    first_seen    DATETIME NOT NULL,
    requested_at  DATETIME NOT NULL,
    hold_since    DATETIME,
    next_retry_at DATETIME NOT NULL,
    announced     BOOLEAN NOT NULL DEFAULT 0,
    hold_ended    BOOLEAN NOT NULL DEFAULT 0
);

-- +goose Down
DROP TABLE pending_agent_wakes;
