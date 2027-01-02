-- +goose Up
-- 091_template_advisories.sql: the security advisories of catalogs, and for which templates Flow reported one.
CREATE TABLE advisory_feeds (
    source_id  TEXT PRIMARY KEY,
    url        TEXT NOT NULL,
    etag       TEXT NOT NULL,
    -- A workfort.armory.v1.AdvisoryFeed.
    feed       TEXT NOT NULL,
    checked_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE template_advisories (
    template_id TEXT NOT NULL REFERENCES workflow_templates(id) ON DELETE CASCADE,
    advisory_id TEXT NOT NULL,
    reported_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (template_id, advisory_id)
);

-- +goose Down
DROP TABLE template_advisories;
DROP TABLE advisory_feeds;
