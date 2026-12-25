-- +goose Up
-- 063_signed_decisions.sql: approvals and rejections keep the signature the
-- approver's device sent, unverified. Gates may require one, and may let callers
-- without the approver role close items. Attachments keep the digest of their
-- bytes, so that what a gate subject names is never deleted.
ALTER TABLE approvals ADD COLUMN signature_json TEXT NOT NULL DEFAULT '';
ALTER TABLE steps ADD COLUMN approval_require_signature BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE steps ADD COLUMN approval_allow_non_approver_close BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE work_item_attachments ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE work_item_attachments DROP COLUMN sha256;
ALTER TABLE steps DROP COLUMN approval_allow_non_approver_close;
ALTER TABLE steps DROP COLUMN approval_require_signature;
ALTER TABLE approvals DROP COLUMN signature_json;
