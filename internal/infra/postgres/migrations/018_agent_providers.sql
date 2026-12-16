-- +goose Up
-- 018_agent_providers.sql: the agent providers of local mode. secret holds
-- plaintext, because workers need it. waiting_for says what a queued worker
-- start waits for: '' is a free VM slot.
CREATE TABLE agent_providers (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL UNIQUE,
    kind       TEXT NOT NULL,
    model      TEXT NOT NULL DEFAULT '',
    base_url   TEXT NOT NULL DEFAULT '',
    auth       TEXT NOT NULL DEFAULT '',
    ca_cert    TEXT NOT NULL DEFAULT '',
    secret     TEXT NOT NULL DEFAULT '',
    generation BIGINT NOT NULL DEFAULT 0,
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX agent_providers_one_default ON agent_providers (is_default) WHERE is_default;

ALTER TABLE worker_spawn_queue ADD COLUMN waiting_for TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE worker_spawn_queue DROP COLUMN waiting_for;
DROP TABLE agent_providers;
