-- +goose Up
-- 015_approved_commit.sql (Postgres): the commit a Lead approved for merging. It
-- lives outside work_items.fields because clients can write those. Items
-- published before this migration keep the commit the publish gate approved.
ALTER TABLE work_items ADD COLUMN approved_commit TEXT NOT NULL DEFAULT '';

UPDATE work_items
SET approved_commit = lower(trim(fields::json ->> 'published_commit'))
WHERE CASE WHEN fields LIKE '%"published_commit"%' THEN json_typeof(fields::json -> 'published_commit') = 'string' ELSE FALSE END;

-- +goose Down
ALTER TABLE work_items DROP COLUMN approved_commit;
