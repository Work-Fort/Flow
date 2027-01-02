-- +goose Up
-- 093_share_drafts.sql: what each user entered to share a template. body is the Proto message of its part as JSON.
CREATE TABLE share_drafts (
    principal   TEXT NOT NULL,
    template_id TEXT NOT NULL REFERENCES workflow_templates(id) ON DELETE CASCADE,
    part        TEXT NOT NULL,
    body        TEXT NOT NULL,
    updated_at  TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (principal, template_id, part)
);

-- +goose Down
DROP TABLE share_drafts;
