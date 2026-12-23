-- +goose Up
-- 053_work_item_tags.sql: tags of each work item, a sorted JSON array of
-- lowercase strings.
ALTER TABLE work_items ADD COLUMN tags TEXT NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE work_items DROP COLUMN tags;
