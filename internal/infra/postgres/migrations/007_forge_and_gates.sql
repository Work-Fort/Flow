-- +goose Up
-- 007_forge_and_gates.sql (PostgreSQL)
-- Adds approval_no_self_approval on gate steps, indexes on external_links,
-- and relaxes the legacy 4-value event_type CHECK constraint on audit_events.

ALTER TABLE steps ADD COLUMN approval_no_self_approval BOOLEAN NOT NULL DEFAULT FALSE;

CREATE UNIQUE INDEX IF NOT EXISTS external_links_item_adapter_ext_uidx
    ON external_links(work_item_id, adapter, service_type, external_id);
CREATE INDEX IF NOT EXISTS external_links_adapter_lookup_idx
    ON external_links(adapter, service_type, external_id);

ALTER TABLE audit_events DROP CONSTRAINT IF EXISTS audit_events_event_type_check;
ALTER TABLE audit_events ADD CONSTRAINT audit_events_event_type_nonempty CHECK (length(event_type) > 0);

-- +goose Down
ALTER TABLE audit_events DROP CONSTRAINT IF EXISTS audit_events_event_type_nonempty;
DROP INDEX IF EXISTS external_links_adapter_lookup_idx;
DROP INDEX IF EXISTS external_links_item_adapter_ext_uidx;
ALTER TABLE steps DROP COLUMN approval_no_self_approval;
