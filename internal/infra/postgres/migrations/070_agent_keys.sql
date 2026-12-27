-- +goose Up
-- 070_agent_keys.sql: TRUE if the key was made for the Hive agent whose ID is its
-- principal. Older keys don't say for whom they were made, so they stay FALSE.
ALTER TABLE api_keys ADD COLUMN agent BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE api_keys DROP COLUMN agent;
