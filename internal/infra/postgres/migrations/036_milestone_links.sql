-- +goose Up
-- 036_milestone_links.sql: a parent milestone links child milestones of any
-- scope (project, team or org). The links form a directed acyclic graph; a
-- parent's item rollup includes the items of all its linked descendants,
-- while each item stays in its own (child) milestone.
CREATE TABLE milestone_links (
    parent_id  TEXT NOT NULL REFERENCES milestones(id) ON DELETE CASCADE,
    child_id   TEXT NOT NULL REFERENCES milestones(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (parent_id, child_id),
    CHECK (parent_id <> child_id)
);
CREATE INDEX idx_milestone_links_child ON milestone_links(child_id);

-- +goose Down
DROP INDEX idx_milestone_links_child;
DROP TABLE milestone_links;
