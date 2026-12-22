-- +goose Up
-- 045_transition_report.sql: the report a worker sends with a transition (its
-- hand-in report), redacted before it is stored.
ALTER TABLE transition_history ADD COLUMN report TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE transition_history DROP COLUMN report;
