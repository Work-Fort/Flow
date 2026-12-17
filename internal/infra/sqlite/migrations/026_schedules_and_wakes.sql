-- +goose Up
-- 026_schedules_and_wakes.sql: centrally managed heartbeat schedules and the
-- wakes waiting for their agents' runners.
CREATE TABLE schedules (
    id            TEXT PRIMARY KEY,
    name          TEXT NOT NULL DEFAULT '',
    agent_id      TEXT NOT NULL DEFAULT '',
    project_id    TEXT NOT NULL DEFAULT '',
    instance_id   TEXT NOT NULL DEFAULT '',
    cron_expr     TEXT NOT NULL DEFAULT '',
    interval_ns   INTEGER NOT NULL DEFAULT 0,
    run_at        DATETIME,
    prompt        TEXT NOT NULL DEFAULT '',
    target        TEXT NOT NULL DEFAULT '',
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    next_run_at   DATETIME,
    last_fired_at DATETIME,
    labels_json   TEXT NOT NULL DEFAULT '',
    payload_json  TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '',
    created_by    TEXT NOT NULL DEFAULT '',
    created_at    DATETIME NOT NULL,
    updated_at    DATETIME NOT NULL
);
CREATE INDEX idx_schedules_due ON schedules(enabled, next_run_at);
CREATE INDEX idx_schedules_agent ON schedules(agent_id);

CREATE TABLE agent_wakes (
    seq          INTEGER PRIMARY KEY AUTOINCREMENT,
    wake_id      TEXT NOT NULL UNIQUE,
    agent_id     TEXT NOT NULL,
    schedule_id  TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    reason       TEXT NOT NULL DEFAULT '',
    prompt       TEXT NOT NULL DEFAULT '',
    fired_at     DATETIME NOT NULL,
    labels_json  TEXT NOT NULL DEFAULT '',
    context_json TEXT NOT NULL DEFAULT '',
    acked_at     DATETIME,
    expires_at   DATETIME NOT NULL,
    created_at   DATETIME NOT NULL
);
CREATE INDEX idx_agent_wakes_pending ON agent_wakes(agent_id, acked_at, seq);
CREATE INDEX idx_agent_wakes_schedule ON agent_wakes(agent_id, schedule_id);
CREATE INDEX idx_agent_wakes_expires ON agent_wakes(expires_at);

-- +goose Down
DROP TABLE agent_wakes;
DROP TABLE schedules;
