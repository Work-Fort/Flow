-- +goose Up
-- 093_work_item_create_idempotency.sql: which work item a caller's idempotency key created.
CREATE TABLE work_item_create_idempotency (
    principal       TEXT NOT NULL,
    instance_id     TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    -- SHA-256 of the normalized request, without the key
    request_hash    TEXT NOT NULL,
    -- Deferred: the key is taken before the item is stored, in one transaction.
    work_item_id    TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
    created_at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (principal, instance_id, idempotency_key)
);

-- +goose Down
DROP TABLE work_item_create_idempotency;
