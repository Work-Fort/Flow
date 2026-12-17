-- +goose Up
-- 025_nexus_jobs.sql: the Nexus jobs Flow submitted for work items and how far
-- Flow got with their outcome, and the webhook-ids of the Nexus events Flow
-- stored (to drop repeats and to ask for a replay after the last one).
CREATE TABLE nexus_jobs (
    job_id           TEXT PRIMARY KEY,
    work_item_id     TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    instance_id      TEXT NOT NULL,
    seq              INTEGER NOT NULL,
    wait_step_id     TEXT NOT NULL,
    on_success       TEXT NOT NULL DEFAULT '',
    on_failure       TEXT NOT NULL DEFAULT '',
    build            BOOLEAN NOT NULL DEFAULT FALSE,
    spec             TEXT NOT NULL DEFAULT '',
    state            TEXT NOT NULL,
    error            TEXT NOT NULL DEFAULT '',
    web_url          TEXT NOT NULL DEFAULT '',
    artifacts        TEXT NOT NULL DEFAULT '',
    artifacts_known  BOOLEAN NOT NULL DEFAULT FALSE,
    artifacts_posted BOOLEAN NOT NULL DEFAULT FALSE,
    result_posted    BOOLEAN NOT NULL DEFAULT FALSE,
    transitioned     BOOLEAN NOT NULL DEFAULT FALSE,
    settled          BOOLEAN NOT NULL DEFAULT FALSE,
    created_at       TIMESTAMPTZ NOT NULL,
    updated_at       TIMESTAMPTZ NOT NULL,
    UNIQUE (work_item_id, seq)
);
CREATE INDEX idx_nexus_jobs_unsettled ON nexus_jobs(settled);

CREATE TABLE nexus_webhook_events (
    subscription_id TEXT NOT NULL,
    webhook_id      TEXT NOT NULL,
    event_type      TEXT NOT NULL,
    received_at     TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (subscription_id, webhook_id)
);

-- +goose Down
DROP TABLE nexus_webhook_events;
DROP TABLE nexus_jobs;
