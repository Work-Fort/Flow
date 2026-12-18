-- +goose Up
-- 032_gate_cards.sql: gate cards, chat question cards whose answers approve
-- or reject a work item at a gate step. One row per question message; at
-- most one card per (work item, step) is open.
CREATE TABLE gate_cards (
    id                        TEXT PRIMARY KEY,
    work_item_id              TEXT NOT NULL,
    instance_id               TEXT NOT NULL,
    step_id                   TEXT NOT NULL,
    channel                   TEXT NOT NULL,
    question_message_id       BIGINT NOT NULL UNIQUE,
    question_seq              BIGINT NOT NULL,
    question                  TEXT NOT NULL DEFAULT '',
    options_json              TEXT NOT NULL,
    allow_other               BOOLEAN NOT NULL DEFAULT FALSE,
    other_action              TEXT NOT NULL DEFAULT '',
    allowed_responders_json   TEXT NOT NULL DEFAULT '[]',
    status                    TEXT NOT NULL,
    resolved_reply_message_id BIGINT NULL,
    resolved_by               TEXT NULL,
    resolved_at               TIMESTAMPTZ NULL,
    created_at                TIMESTAMPTZ NOT NULL
);
CREATE INDEX idx_gate_cards_work_item ON gate_cards(work_item_id, step_id, status);

-- +goose Down
DROP INDEX idx_gate_cards_work_item;
DROP TABLE gate_cards;
