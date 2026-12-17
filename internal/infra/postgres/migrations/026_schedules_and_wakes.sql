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
    interval_ns   BIGINT NOT NULL DEFAULT 0,
    run_at        TIMESTAMPTZ,
    prompt        TEXT NOT NULL DEFAULT '',
    target        TEXT NOT NULL DEFAULT '',
    enabled       BOOLEAN NOT NULL DEFAULT TRUE,
    next_run_at   TIMESTAMPTZ,
    last_fired_at TIMESTAMPTZ,
    labels_json   TEXT NOT NULL DEFAULT '',
    payload_json  TEXT NOT NULL DEFAULT '',
    metadata_json TEXT NOT NULL DEFAULT '',
    created_by    TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_schedules_due ON schedules(enabled, next_run_at);
CREATE INDEX idx_schedules_agent ON schedules(agent_id);

CREATE TABLE agent_wakes (
    seq          BIGSERIAL PRIMARY KEY,
    wake_id      TEXT NOT NULL UNIQUE,
    agent_id     TEXT NOT NULL,
    schedule_id  TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL DEFAULT '',
    reason       TEXT NOT NULL DEFAULT '',
    prompt       TEXT NOT NULL DEFAULT '',
    fired_at     TIMESTAMPTZ NOT NULL,
    labels_json  TEXT NOT NULL DEFAULT '',
    context_json TEXT NOT NULL DEFAULT '',
    acked_at     TIMESTAMPTZ,
    expires_at   TIMESTAMPTZ NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_agent_wakes_pending ON agent_wakes(agent_id, acked_at, seq);
CREATE INDEX idx_agent_wakes_schedule ON agent_wakes(agent_id, schedule_id);
CREATE INDEX idx_agent_wakes_expires ON agent_wakes(expires_at);

-- +goose Down
DROP TABLE agent_wakes;
DROP TABLE schedules;
