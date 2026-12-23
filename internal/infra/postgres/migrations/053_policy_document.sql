-- +goose Up
-- 053_policy_document.sql: the HuJSON source of a policy revision, with its
-- comments and the keys Flow does not use ('' in older revisions), and the
-- revision that a rollback restored.
ALTER TABLE policy_revisions ADD COLUMN document TEXT NOT NULL DEFAULT '';
ALTER TABLE policy_revisions ADD COLUMN rolled_back_from INTEGER;

-- +goose Down
ALTER TABLE policy_revisions DROP COLUMN rolled_back_from;
ALTER TABLE policy_revisions DROP COLUMN document;
