-- +goose Up
-- 030_scheduled_items_and_timed_wakes.sql: schedules that create a work item
-- on every run (work_item_json), schedules bound to one work item
-- (work_item_id, only_in_step_id), the work item a wake is for, and template
-- steps that arm a timed wake from a work item field (timed_wake_json).
ALTER TABLE schedules ADD COLUMN work_item_json TEXT NOT NULL DEFAULT '';
ALTER TABLE schedules ADD COLUMN work_item_id TEXT NOT NULL DEFAULT '';
ALTER TABLE schedules ADD COLUMN only_in_step_id TEXT NOT NULL DEFAULT '';
CREATE INDEX idx_schedules_work_item ON schedules(work_item_id);
ALTER TABLE agent_wakes ADD COLUMN work_item_id TEXT NOT NULL DEFAULT '';
ALTER TABLE steps ADD COLUMN timed_wake_json TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE steps DROP COLUMN timed_wake_json;
ALTER TABLE agent_wakes DROP COLUMN work_item_id;
DROP INDEX idx_schedules_work_item;
ALTER TABLE schedules DROP COLUMN only_in_step_id;
ALTER TABLE schedules DROP COLUMN work_item_id;
ALTER TABLE schedules DROP COLUMN work_item_json;
