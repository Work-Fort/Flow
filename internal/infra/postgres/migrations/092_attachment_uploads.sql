-- +goose Up
-- 092_attachment_uploads.sql: files that clients send straight to the object
-- storage, the queue of stored objects to delete, and files kept in the database.
-- Times are in milliseconds since 1970, so that the triggers can write them too.
ALTER TABLE work_item_attachments ADD COLUMN inline_safe BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE work_item_attachments ADD COLUMN quota_id TEXT NOT NULL DEFAULT '';
-- whether the reservation quota_id is known to be committed
ALTER TABLE work_item_attachments ADD COLUMN quota_committed BOOLEAN NOT NULL DEFAULT FALSE;
CREATE INDEX idx_work_item_attachments_reserved ON work_item_attachments(id) WHERE quota_id <> '' AND NOT quota_committed;

CREATE TABLE attachment_uploads (
    id              TEXT PRIMARY KEY,
    work_item_id    TEXT NOT NULL,
    filename        TEXT NOT NULL,
    content_type    TEXT NOT NULL,
    size_bytes      BIGINT NOT NULL,
    staging_key     TEXT NOT NULL,
    -- the caller's claim
    declared_sha256 TEXT NOT NULL,
    quota_id        TEXT NOT NULL,
    created_by      TEXT NOT NULL,
    created_ms      BIGINT NOT NULL,
    commit_by_ms    BIGINT NOT NULL,
    -- empty while the upload is pending
    attachment_id   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_attachment_uploads_item ON attachment_uploads(work_item_id) WHERE attachment_id = '';
CREATE INDEX idx_attachment_uploads_creator ON attachment_uploads(created_by, created_ms);
CREATE INDEX idx_attachment_uploads_due ON attachment_uploads(commit_by_ms);

CREATE TABLE object_deletions (
    storage_key   TEXT PRIMARY KEY,
    -- the quota reservation to give back once the object is gone
    quota_id      TEXT NOT NULL DEFAULT '',
    not_before_ms BIGINT NOT NULL DEFAULT 0,
    -- when to delete it once more, or 0
    again_ms      BIGINT NOT NULL DEFAULT 0,
    -- until when a sweeper works on it, or 0
    claimed_ms    BIGINT NOT NULL DEFAULT 0,
    attempts      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_object_deletions_due ON object_deletions(not_before_ms);

CREATE TABLE media_objects (
    storage_key TEXT PRIMARY KEY,
    -- NULL until all parts are there
    size_bytes  BIGINT NULL
);
CREATE TABLE media_object_parts (
    storage_key TEXT NOT NULL,
    seq         BIGINT NOT NULL,
    data        BYTEA NOT NULL,
    PRIMARY KEY (storage_key, seq)
);

-- However an attachment goes, its object is queued.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION media_attachment_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO object_deletions (storage_key, quota_id)
        SELECT OLD.storage_key, OLD.quota_id
        WHERE NOT EXISTS (SELECT 1 FROM work_item_attachments a WHERE a.storage_key = OLD.storage_key)
        ON CONFLICT (storage_key) DO UPDATE SET quota_id = excluded.quota_id, not_before_ms = 0, again_ms = 0;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER media_attachment_delete AFTER DELETE ON work_item_attachments FOR EACH ROW EXECUTE FUNCTION media_attachment_delete();
-- Attachments have no foreign key to their item.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION media_item_delete() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    DELETE FROM work_item_attachments WHERE work_item_id = OLD.id;
    UPDATE attachment_uploads SET commit_by_ms = 0 WHERE work_item_id = OLD.id AND attachment_id = '';
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER media_item_delete AFTER DELETE ON work_items FOR EACH ROW EXECUTE FUNCTION media_item_delete();

-- +goose Down
DROP TRIGGER media_item_delete ON work_items;
DROP FUNCTION media_item_delete();
DROP TRIGGER media_attachment_delete ON work_item_attachments;
DROP FUNCTION media_attachment_delete();
DROP TABLE media_object_parts;
DROP TABLE media_objects;
DROP TABLE object_deletions;
DROP TABLE attachment_uploads;
DROP INDEX idx_work_item_attachments_reserved;
ALTER TABLE work_item_attachments DROP COLUMN quota_committed;
ALTER TABLE work_item_attachments DROP COLUMN quota_id;
ALTER TABLE work_item_attachments DROP COLUMN inline_safe;
