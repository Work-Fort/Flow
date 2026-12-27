-- +goose Up
-- 071_ceremonies.sql: hardware-key ceremonies, and the recipients and actions
-- that they may be for. Nothing here is secret. Times are Unix milliseconds,
-- but expires_at is in seconds.
CREATE TABLE ceremonies (
    id                  TEXT PRIMARY KEY,
    -- workfort.flow.v1.CeremonyState
    state               INTEGER NOT NULL,
    -- workfort.flow.v1.CeremonyErrorCode: why Flow itself ended it, or 0
    end_code            INTEGER NOT NULL DEFAULT 0,
    -- workfort.flow.v1.CeremonyRequest as ProtoJSON
    request             TEXT NOT NULL,
    requester_issuer    TEXT NOT NULL,
    requester_subject   TEXT NOT NULL,
    operator_issuer     TEXT NOT NULL,
    operator_subject    TEXT NOT NULL,
    delivery_service_id TEXT NOT NULL,
    -- empty for a ceremony without a work item. No foreign key: the record
    -- outlives the item.
    work_item_id        TEXT NOT NULL,
    step_id             TEXT NOT NULL,
    gate_revision       TEXT NOT NULL,
    gate_pending        BOOLEAN NOT NULL DEFAULT FALSE,
    -- SHA-256 of the receipt's idempotency key, NULL until there is one
    receipt_key         TEXT,
    receipt_body        TEXT NOT NULL DEFAULT '',
    expires_at          BIGINT NOT NULL,
    created_at          BIGINT NOT NULL,
    UNIQUE (delivery_service_id, receipt_key)
);
CREATE INDEX idx_ceremonies_state ON ceremonies (state, expires_at);
CREATE INDEX idx_ceremonies_created ON ceremonies (created_at, id);
CREATE INDEX idx_ceremonies_operator ON ceremonies (operator_issuer, operator_subject, state);
CREATE INDEX idx_ceremonies_gate ON ceremonies (work_item_id, step_id);

-- One row: domain.CeremonyRegistry as JSON.
CREATE TABLE ceremony_registry (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    document TEXT NOT NULL
);
INSERT INTO ceremony_registry (id, document) VALUES (1, '{}');

-- +goose Down
DROP TABLE ceremony_registry;
DROP TABLE ceremonies;
