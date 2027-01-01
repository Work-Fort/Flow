-- +goose Up
-- 088_comment_sharkfin_message.sql: a comment keeps the Sharkfin message that its
-- notice became, so that clients can show that message's reactions with it. Empty
-- and 0 for a comment without one.
ALTER TABLE work_item_comments ADD COLUMN sharkfin_channel TEXT NOT NULL DEFAULT '';
ALTER TABLE work_item_comments ADD COLUMN sharkfin_message_id INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE work_item_comments DROP COLUMN sharkfin_message_id;
ALTER TABLE work_item_comments DROP COLUMN sharkfin_channel;
