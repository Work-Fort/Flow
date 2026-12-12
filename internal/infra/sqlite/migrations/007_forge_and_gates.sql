-- +goose Up
-- 007_forge_and_gates.sql (SQLite)
-- Adds approval_no_self_approval on gate steps, indexes on external_links,
-- and drops the legacy 4-value event_type CHECK constraint on audit_events.

ALTER TABLE steps ADD COLUMN approval_no_self_approval INTEGER NOT NULL DEFAULT 0;

CREATE UNIQUE INDEX IF NOT EXISTS external_links_item_adapter_ext_uidx
    ON external_links(work_item_id, adapter, service_type, external_id);
CREATE INDEX IF NOT EXISTS external_links_adapter_lookup_idx
    ON external_links(adapter, service_type, external_id);

CREATE TABLE audit_events_new (
    id               TEXT PRIMARY KEY,
    occurred_at      DATETIME NOT NULL DEFAULT (datetime('now')),
    event_type       TEXT NOT NULL CHECK (length(event_type) > 0),
    agent_id         TEXT NOT NULL,
    agent_name       TEXT NOT NULL DEFAULT '',
    workflow_id      TEXT NOT NULL,
    role             TEXT NOT NULL DEFAULT '',
    project          TEXT NOT NULL DEFAULT '',
    lease_expires_at DATETIME,
    payload          TEXT NOT NULL DEFAULT '{}'
);
INSERT INTO audit_events_new (id, occurred_at, event_type, agent_id, agent_name, workflow_id, role, project, lease_expires_at, payload)
    SELECT id, occurred_at, event_type, agent_id, agent_name, workflow_id, role, project, lease_expires_at, payload FROM audit_events;
DROP TABLE audit_events;
ALTER TABLE audit_events_new RENAME TO audit_events;
CREATE INDEX audit_events_workflow_idx ON audit_events(workflow_id, occurred_at);
CREATE INDEX audit_events_agent_idx    ON audit_events(agent_id, occurred_at);
CREATE INDEX audit_events_type_idx     ON audit_events(event_type, occurred_at);
CREATE INDEX audit_events_project_idx  ON audit_events(project, occurred_at);

-- +goose Down
DROP INDEX IF EXISTS external_links_adapter_lookup_idx;
DROP INDEX IF EXISTS external_links_item_adapter_ext_uidx;
ALTER TABLE steps DROP COLUMN approval_no_self_approval;
