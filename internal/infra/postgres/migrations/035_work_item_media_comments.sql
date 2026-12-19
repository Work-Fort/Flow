-- +goose Up
-- 035_work_item_media_comments.sql: files attached to work items (their
-- bytes live in Flow's media store under storage_key) and the comments of a
-- work item's discussion. A deleted comment keeps its row (deleted_at).
CREATE TABLE work_item_attachments (
    id                     TEXT PRIMARY KEY,
    work_item_id           TEXT NOT NULL,
    filename               TEXT NOT NULL,
    content_type           TEXT NOT NULL DEFAULT '',
    size_bytes             BIGINT NOT NULL DEFAULT 0,
    storage_key            TEXT NOT NULL,
    sharkfin_attachment_id TEXT NOT NULL DEFAULT '',
    source                 TEXT NOT NULL DEFAULT '',
    created_by             TEXT NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_work_item_attachments_item ON work_item_attachments(work_item_id, created_at);

CREATE TABLE work_item_comments (
    id                  TEXT PRIMARY KEY,
    work_item_id        TEXT NOT NULL,
    author_principal    TEXT NOT NULL DEFAULT '',
    author_display_name TEXT NOT NULL DEFAULT '',
    body                TEXT NOT NULL DEFAULT '',
    attachment_ids      TEXT NOT NULL DEFAULT '[]',
    kind                TEXT NOT NULL DEFAULT 'comment',
    created_at          TIMESTAMPTZ NOT NULL,
    edited_at           TIMESTAMPTZ NULL,
    deleted_at          TIMESTAMPTZ NULL
);
CREATE INDEX idx_work_item_comments_item ON work_item_comments(work_item_id, created_at);

-- +goose Down
DROP INDEX idx_work_item_comments_item;
DROP TABLE work_item_comments;
DROP INDEX idx_work_item_attachments_item;
DROP TABLE work_item_attachments;
