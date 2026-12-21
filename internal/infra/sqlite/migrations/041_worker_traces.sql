-- +goose Up
-- 041_worker_traces.sql: sanitized worker traces for model research. Restricted
-- tables: never an attachment or an audit body. Capture is off unless a policy
-- row enables it.
CREATE TABLE worker_trace_policies (
    instance_id                TEXT PRIMARY KEY REFERENCES workflow_instances(id) ON DELETE CASCADE,
    enabled                    INTEGER NOT NULL DEFAULT 0,
    repo                       TEXT NOT NULL DEFAULT '',
    work_item_id               TEXT NOT NULL DEFAULT '',
    images                     TEXT NOT NULL DEFAULT '[]',
    max_bytes                  INTEGER NOT NULL DEFAULT 0,
    retention_days             INTEGER NOT NULL DEFAULT 0,
    incomplete_retention_days  INTEGER NOT NULL DEFAULT 0,
    updated_at                 DATETIME NOT NULL
);

CREATE TABLE worker_trace_attempts (
    attempt_id                 TEXT PRIMARY KEY,
    work_item_id               TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    instance_id                TEXT NOT NULL,
    capability_hash            TEXT NOT NULL DEFAULT '',
    isolation                  TEXT NOT NULL DEFAULT 'unverified',
    max_bytes                  INTEGER NOT NULL,
    redactions                 TEXT NOT NULL DEFAULT '{}',
    accepted_seq               INTEGER NOT NULL DEFAULT 0,
    bytes                      INTEGER NOT NULL DEFAULT 0,
    end_event                  INTEGER NOT NULL DEFAULT 0,
    end_complete               INTEGER NOT NULL DEFAULT 0,
    marked_partial             INTEGER NOT NULL DEFAULT 0,
    incomplete                 INTEGER NOT NULL DEFAULT 0,
    retention_days             INTEGER NOT NULL,
    incomplete_retention_days  INTEGER NOT NULL,
    created_at                 DATETIME NOT NULL,
    closed_at                  DATETIME
);
CREATE INDEX worker_trace_attempts_item ON worker_trace_attempts (work_item_id, created_at);

CREATE TABLE worker_trace_events (
    attempt_id TEXT NOT NULL REFERENCES worker_trace_attempts(attempt_id) ON DELETE CASCADE,
    seq        INTEGER NOT NULL,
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
