-- +goose Up
-- 065_notice_mentions.sql: which kinds of chat notice may tag each user. NULL
-- is not set: the kind has its default.
ALTER TABLE user_preferences ADD COLUMN mention_comments BOOLEAN;
ALTER TABLE user_preferences ADD COLUMN mention_reviews BOOLEAN;
ALTER TABLE user_preferences ADD COLUMN mention_status BOOLEAN;
ALTER TABLE user_preferences ADD COLUMN mention_gate_cards BOOLEAN;

-- +goose Down
ALTER TABLE user_preferences DROP COLUMN mention_comments;
ALTER TABLE user_preferences DROP COLUMN mention_reviews;
ALTER TABLE user_preferences DROP COLUMN mention_status;
ALTER TABLE user_preferences DROP COLUMN mention_gate_cards;
