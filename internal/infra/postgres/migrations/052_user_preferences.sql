-- +goose Up
-- 052_user_preferences.sql: preferences of each user. A NULL preference is not
-- set. badge_due_within is in nanoseconds.
CREATE TABLE user_preferences (
    principal        TEXT PRIMARY KEY,
    badge_due_within BIGINT,
    updated_at       TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE user_preferences;
