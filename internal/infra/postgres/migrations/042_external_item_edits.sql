-- +goose Up
-- 042_external_item_edits.sql: work items that callers of an additional OIDC
-- issuer created or edited, or that rules filled with their text. An item is
-- marked before it is written, so this has no foreign key.
CREATE TABLE external_item_edits (
    work_item_id TEXT PRIMARY KEY,
    marked_at    TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE external_item_edits;
