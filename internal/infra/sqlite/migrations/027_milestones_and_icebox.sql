-- +goose Up
-- 027_milestones_and_icebox.sql: ordered milestones per scope, and the
-- planning place (milestone, bucket, rank) of every work item.
CREATE TABLE milestones (
    id           TEXT PRIMARY KEY,
    key          TEXT NOT NULL,
    name         TEXT NOT NULL,
    description  TEXT NOT NULL DEFAULT '',
    scope_type   TEXT NOT NULL CHECK (scope_type IN ('project', 'team', 'org')),
    scope_id     TEXT NOT NULL,
    status       TEXT NOT NULL DEFAULT 'planned' CHECK (status IN ('active', 'planned', 'completed')),
    position     INTEGER NOT NULL DEFAULT 0,
    target_date  DATETIME,
    completed_at DATETIME,
    created_at   DATETIME NOT NULL,
    updated_at   DATETIME NOT NULL,
    UNIQUE (scope_type, scope_id, key)
);
-- Several active milestones per scope are allowed; their (and the planned
-- ones') positions are a strict order without ties.
CREATE UNIQUE INDEX idx_milestones_position ON milestones(scope_type, scope_id, status, position)
    WHERE status IN ('active', 'planned');

ALTER TABLE work_items ADD COLUMN milestone_id TEXT REFERENCES milestones(id) ON DELETE SET NULL;
ALTER TABLE work_items ADD COLUMN bucket TEXT NOT NULL DEFAULT 'backlog' CHECK (bucket IN ('backlog', 'icebox'));
ALTER TABLE work_items ADD COLUMN rank BIGINT NOT NULL DEFAULT 0;

-- Existing items keep their creation order in the unassigned backlog.
UPDATE work_items SET rank = 1024 * (
    SELECT COUNT(*) FROM work_items w2
    WHERE w2.created_at < work_items.created_at
       OR (w2.created_at = work_items.created_at AND w2.id <= work_items.id));

CREATE INDEX idx_work_items_milestone_rank ON work_items(milestone_id, bucket, rank);
CREATE INDEX idx_work_items_instance_bucket_rank ON work_items(instance_id, bucket, rank);

-- +goose Down
DROP INDEX idx_work_items_instance_bucket_rank;
DROP INDEX idx_work_items_milestone_rank;
ALTER TABLE work_items DROP COLUMN rank;
ALTER TABLE work_items DROP COLUMN bucket;
ALTER TABLE work_items DROP COLUMN milestone_id;
DROP TABLE milestones;
