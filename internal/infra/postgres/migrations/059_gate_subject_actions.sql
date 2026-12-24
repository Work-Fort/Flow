-- +goose Up
-- 059_gate_subject_actions.sql: the action inputs of each saved gate subject,
-- one row per input, so items can be searched by them. Written with the
-- subject. Only inputs a search can name are here (domain.SearchableAction);
-- gate_subjects.action_json has them all.
CREATE TABLE gate_subject_actions (
    subject_id TEXT NOT NULL REFERENCES gate_subjects(id) ON DELETE CASCADE,
    key        TEXT NOT NULL,
    value      TEXT NOT NULL,
    PRIMARY KEY (subject_id, key)
);
CREATE INDEX idx_gate_subject_actions_key_value ON gate_subject_actions (key, value, subject_id);
CREATE INDEX idx_gate_subjects_kind ON gate_subjects (kind);

-- A subject without inputs is stored as null, and text cannot hold a NUL (\u0000).
INSERT INTO gate_subject_actions (subject_id, key, value)
SELECT g.id, a.key, a.value FROM gate_subjects g,
  json_each_text(CASE WHEN g.action_json LIKE '{%' AND strpos(g.action_json, '\u0000') = 0 THEN g.action_json ELSE '{}' END::json) a
WHERE octet_length(a.key) BETWEEN 1 AND 63 AND octet_length(a.value) <= 256;

-- +goose Down
DROP INDEX idx_gate_subjects_kind;
DROP TABLE gate_subject_actions;
