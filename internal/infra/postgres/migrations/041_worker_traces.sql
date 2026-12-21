-- +goose Up
-- 041_worker_traces.sql: sanitized worker traces for model research. Restricted
-- tables: never an attachment or an audit body. Capture is off unless a policy
-- row enables it.
CREATE TABLE worker_trace_policies (
    instance_id                TEXT PRIMARY KEY REFERENCES workflow_instances(id) ON DELETE CASCADE,
    enabled                    BOOLEAN NOT NULL DEFAULT FALSE,
    repo                       TEXT NOT NULL DEFAULT '',
    work_item_id               TEXT NOT NULL DEFAULT '',
    images                     TEXT NOT NULL DEFAULT '[]',
    max_bytes                  BIGINT NOT NULL DEFAULT 0,
    retention_days             INTEGER NOT NULL DEFAULT 0,
    incomplete_retention_days  INTEGER NOT NULL DEFAULT 0,
    updated_at                 TIMESTAMPTZ NOT NULL
);

CREATE TABLE worker_trace_attempts (
    attempt_id                 TEXT PRIMARY KEY,
    work_item_id               TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    instance_id                TEXT NOT NULL,
    capability_hash            TEXT NOT NULL DEFAULT '',
    isolation                  TEXT NOT NULL DEFAULT 'unverified',
    max_bytes                  BIGINT NOT NULL,
    redactions                 TEXT NOT NULL DEFAULT '{}',
    accepted_seq               BIGINT NOT NULL DEFAULT 0,
    bytes                      BIGINT NOT NULL DEFAULT 0,
    end_event                  BOOLEAN NOT NULL DEFAULT FALSE,
    end_complete               BOOLEAN NOT NULL DEFAULT FALSE,
    marked_partial             BOOLEAN NOT NULL DEFAULT FALSE,
    incomplete                 BOOLEAN NOT NULL DEFAULT FALSE,
    retention_days             INTEGER NOT NULL,
    incomplete_retention_days  INTEGER NOT NULL,
    created_at                 TIMESTAMPTZ NOT NULL,
    closed_at                  TIMESTAMPTZ
);
CREATE INDEX worker_trace_attempts_item ON worker_trace_attempts (work_item_id, created_at);

CREATE TABLE worker_trace_events (
    attempt_id TEXT NOT NULL REFERENCES worker_trace_attempts(attempt_id) ON DELETE CASCADE,
    seq        BIGINT NOT NULL,
    kind       TEXT NOT NULL,
    call_id    TEXT NOT NULL DEFAULT '',
    body       TEXT NOT NULL,
    PRIMARY KEY (attempt_id, seq)
);
CREATE INDEX worker_trace_events_call ON worker_trace_events (attempt_id, call_id) WHERE call_id <> '';

-- +goose Down
DROP TABLE worker_trace_events;
DROP TABLE worker_trace_attempts;
DROP TABLE worker_trace_policies;
