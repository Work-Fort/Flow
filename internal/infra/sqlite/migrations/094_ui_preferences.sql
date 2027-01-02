-- +goose Up
-- 094_ui_preferences.sql: how each user set up the web UI. NULL is not set: the
-- default applies. The view and scope of a board are kept per instance; a row
-- may outlive its instance.
ALTER TABLE user_preferences ADD COLUMN quick_view_discussion_hidden BOOLEAN;
CREATE TABLE user_workspace_preferences (
    principal   TEXT NOT NULL,
    instance_id TEXT NOT NULL,
    view        TEXT,
    scope       TEXT,
    PRIMARY KEY (principal, instance_id)
);

-- +goose Down
DROP TABLE user_workspace_preferences;
ALTER TABLE user_preferences DROP COLUMN quick_view_discussion_hidden;
