-- +goose Up
-- 039_on_behalf_of.sql: triggered_by and agent_id name who really acted, the
-- authenticated caller. on_behalf_of keeps another name the client gave.
ALTER TABLE transition_history ADD COLUMN on_behalf_of TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN on_behalf_of TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE approvals DROP COLUMN on_behalf_of;
ALTER TABLE transition_history DROP COLUMN on_behalf_of;
