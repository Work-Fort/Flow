-- +goose Up
-- 089_resource_shares.sql: which grants of a shared resource an agent was told
-- about, and wakes that never start a sleeping agent.
CREATE TABLE resource_shares (
    source_service     TEXT NOT NULL,
    resource_id        TEXT NOT NULL,
    recipient_agent_id TEXT NOT NULL,
    version            TEXT NOT NULL,
    shared_wake_id     TEXT NOT NULL DEFAULT '',
    revoked_wake_id    TEXT NOT NULL DEFAULT '',
    revoked_at         TIMESTAMPTZ,
    created_at         TIMESTAMPTZ NOT NULL,
    updated_at         TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (source_service, resource_id, recipient_agent_id, version)
);
CREATE INDEX idx_resource_shares_updated ON resource_shares(updated_at);
ALTER TABLE agent_wakes ADD COLUMN online_only BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE agent_wakes DROP COLUMN online_only;
DROP TABLE resource_shares;
