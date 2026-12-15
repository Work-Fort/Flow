-- +goose Up
-- 012_github_event_cursors.sql: read position of each workflow instance in
-- Combine's per-repository upstream event feed.
CREATE TABLE github_event_cursors (
    instance_id TEXT NOT NULL,
    repo        TEXT NOT NULL,
    feed_id     TEXT NOT NULL DEFAULT '',
    after_seq   BIGINT NOT NULL DEFAULT 0,
    primed      BOOLEAN NOT NULL DEFAULT FALSE,
    baseline_at TIMESTAMPTZ,
    PRIMARY KEY (instance_id, repo)
);

-- +goose Down
DROP TABLE github_event_cursors;
