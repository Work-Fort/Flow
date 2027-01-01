-- +goose Up
-- 087_gate_cards_subject.sql: gate cards keep the subject they were posted for,
-- gates may name who has to approve, and links between items may be required
-- approvals, which only the blocking item's approval satisfies.
ALTER TABLE gate_cards ADD COLUMN subject_id TEXT NOT NULL DEFAULT '';
ALTER TABLE gate_cards ADD COLUMN subject_digest TEXT NOT NULL DEFAULT '';
ALTER TABLE steps ADD COLUMN approval_human_only BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE steps ADD COLUMN approval_allowed_approvers_json TEXT NOT NULL DEFAULT '';
ALTER TABLE external_links ADD COLUMN required_approval BOOLEAN NOT NULL DEFAULT FALSE;

-- +goose Down
ALTER TABLE external_links DROP COLUMN required_approval;
ALTER TABLE steps DROP COLUMN approval_allowed_approvers_json;
ALTER TABLE steps DROP COLUMN approval_human_only;
ALTER TABLE gate_cards DROP COLUMN subject_digest;
ALTER TABLE gate_cards DROP COLUMN subject_id;
