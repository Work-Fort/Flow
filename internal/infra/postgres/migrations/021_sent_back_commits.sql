-- +goose Up
-- 021_sent_back_commits.sql: the branch tip an item had when it was last sent
-- back for rework. It lives outside work_items.fields because clients can write
-- those. Items already in rework have no row and get no extra check.
CREATE TABLE sent_back_commits (
    work_item_id TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    repo         TEXT NOT NULL,
    branch       TEXT NOT NULL,
    commit_sha   TEXT NOT NULL,
    recorded_at  TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE sent_back_commits;
