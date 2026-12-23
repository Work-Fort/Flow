-- +goose Up
-- 055_build_owner.sql: which authenticated principal caused a transition, who
-- had Flow merge an item's pull request, and the owner Flow named on a Nexus
-- job with an output sink.
ALTER TABLE transition_history ADD COLUMN principal_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE transition_history ADD COLUMN principal TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN owner TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN owner_kind TEXT NOT NULL DEFAULT '';

CREATE TABLE pr_mergers (
    work_item_id TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    pr_number    BIGINT NOT NULL,
    head_sha     TEXT NOT NULL,
    kind         TEXT NOT NULL,
    principal    TEXT NOT NULL,
    recorded_at  TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE pr_mergers;
ALTER TABLE nexus_jobs DROP COLUMN owner_kind;
ALTER TABLE nexus_jobs DROP COLUMN owner;
ALTER TABLE transition_history DROP COLUMN principal;
ALTER TABLE transition_history DROP COLUMN principal_kind;
