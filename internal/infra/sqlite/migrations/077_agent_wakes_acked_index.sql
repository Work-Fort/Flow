-- +goose Up
-- 077_agent_wakes_acked_index.sql: deleting old acknowledged wakes, which happens
-- every minute, read the whole table while it held SQLite's write lock.
CREATE INDEX idx_agent_wakes_acked ON agent_wakes(acked_at) WHERE acked_at IS NOT NULL;

-- +goose Down
DROP INDEX idx_agent_wakes_acked;
