-- +goose Up
-- 080_peer_intakes.sql: what other forts hand to an instance. A row is no work
-- item, and nothing reads this table to start work.
CREATE TABLE peer_intakes (
    seq              INTEGER PRIMARY KEY AUTOINCREMENT,
    id               TEXT NOT NULL UNIQUE,
    instance_id      TEXT NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
    -- the authenticated subject that submitted it
    sender_principal TEXT NOT NULL,
    handoff_id       TEXT NOT NULL,
    -- workfort.flow.v1.PeerIntakeKind and PeerIntakeState
    kind             INTEGER NOT NULL,
    state            INTEGER NOT NULL,
    -- from this fort's configuration, never from the sender
    source_fort_id   TEXT NOT NULL,
    target_fort_id   TEXT NOT NULL,
    payload_sha256   TEXT NOT NULL,
    title            TEXT NOT NULL,
    summary          TEXT NOT NULL,
    severity         TEXT NOT NULL,
    source_ref       TEXT NOT NULL,
    -- PeerRevisionOffer as JSON, for a fix offer
    revision_offer   TEXT,
    public_note      TEXT NOT NULL DEFAULT '',
    -- no foreign key: it stays when the item is deleted
    work_item_id     TEXT,
    -- PeerRevisionBinding as JSON, written once with the decision
    revision_binding TEXT,
    decided_by       TEXT NOT NULL DEFAULT '',
    decided_by_kind  TEXT NOT NULL DEFAULT '',
    -- Unix microseconds
    decided_at       BIGINT NOT NULL DEFAULT 0,
    received_at      BIGINT NOT NULL,
    updated_at       BIGINT NOT NULL,
    UNIQUE (sender_principal, instance_id, handoff_id)
);
CREATE INDEX idx_peer_intakes_instance ON peer_intakes(instance_id, seq);
CREATE UNIQUE INDEX idx_peer_intakes_work_item ON peer_intakes(work_item_id) WHERE work_item_id IS NOT NULL;

-- +goose Down
DROP TABLE peer_intakes;
