-- +goose Up
-- 048_gate_subjects.sql: what the approvals of a gate are for. A gate step may
-- describe its subject; Flow saves the exact action when an item enters the
-- gate (one row per entry, never changed) and approvals name that row. Nexus
-- jobs keep the commit they built and the receipt of their output sink.
ALTER TABLE steps ADD COLUMN approval_subject_json TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN commit_sha TEXT NOT NULL DEFAULT '';
ALTER TABLE nexus_jobs ADD COLUMN sink_receipt TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN approver_kind TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN approver_principal TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN subject_id TEXT NOT NULL DEFAULT '';
ALTER TABLE approvals ADD COLUMN subject_digest TEXT NOT NULL DEFAULT '';

CREATE TABLE gate_subjects (
    id           TEXT PRIMARY KEY,
    work_item_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    seq          INTEGER NOT NULL,
    step_id      TEXT NOT NULL,
    kind         TEXT NOT NULL,
    ref          TEXT NOT NULL,
    digest       TEXT NOT NULL,
    details_json TEXT NOT NULL,
    action_json  TEXT NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL,
    UNIQUE (work_item_id, seq)
);

-- +goose Down
DROP TABLE gate_subjects;
ALTER TABLE approvals DROP COLUMN subject_digest;
ALTER TABLE approvals DROP COLUMN subject_id;
ALTER TABLE approvals DROP COLUMN approver_principal;
ALTER TABLE approvals DROP COLUMN approver_kind;
ALTER TABLE nexus_jobs DROP COLUMN sink_receipt;
ALTER TABLE nexus_jobs DROP COLUMN commit_sha;
ALTER TABLE steps DROP COLUMN approval_subject_json;
