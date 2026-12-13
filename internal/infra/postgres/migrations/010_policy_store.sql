-- +goose Up
-- 010_policy_store.sql: immutable versioned runtime authorization policy.
CREATE TABLE policy_revisions (
    revision    INTEGER PRIMARY KEY,
    groups_json TEXT NOT NULL,
    rules_json  TEXT NOT NULL,
    source      TEXT NOT NULL,
    actor       TEXT NOT NULL,
    comment     TEXT NOT NULL DEFAULT '',
    sha256      TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE policy_revisions;
