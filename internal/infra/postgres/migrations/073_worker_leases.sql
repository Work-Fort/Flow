-- +goose Up
-- 073_worker_leases.sql: the lease of each worker attempt, which Hive reads
-- before it issues a certificate for the attempt. Workers that run during the
-- upgrade have none, so nothing is issued for them.
CREATE TABLE worker_leases (
    attempt_id       TEXT PRIMARY KEY,
    work_item_id     TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    agent_id         TEXT NOT NULL,
    generation       BIGINT NOT NULL CHECK (generation > 0),
    node_id          TEXT NOT NULL,
    secrets_drive_id TEXT NOT NULL,
    granted_at       TIMESTAMPTZ NOT NULL,
    expires_at       TIMESTAMPTZ NOT NULL,
    ended_at         TIMESTAMPTZ
);
CREATE INDEX idx_worker_leases_item ON worker_leases (work_item_id);

-- +goose Down
DROP TABLE worker_leases;
