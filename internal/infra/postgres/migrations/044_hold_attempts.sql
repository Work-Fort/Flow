-- +goose Up
-- 044_hold_attempts.sql: the current attempt of each hold target. A worker's
-- is its spawn attempt and Nexus VM, a persistent agent's the runner
-- incarnation it last long-polled with. Runner acks must name it.
CREATE TABLE hold_attempts (
    target_kind      TEXT NOT NULL,
    target_id        TEXT NOT NULL,
    spawn_attempt_id TEXT NOT NULL DEFAULT '',
    vm_id            TEXT NOT NULL DEFAULT '',
    incarnation_id   TEXT NOT NULL DEFAULT '',
    updated_at       TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (target_kind, target_id)
);
CREATE INDEX hold_attempts_vm ON hold_attempts (vm_id) WHERE vm_id <> '';

-- +goose Down
DROP TABLE hold_attempts;
