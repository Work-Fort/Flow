-- +goose Up
-- 043_holds.sql: holds of workers and persistent agents. A hold is never
-- deleted; generation counts the holds of a target and is never reused. It
-- stores no prompts and no secrets.
CREATE TABLE holds (
    id                        TEXT PRIMARY KEY,
    target_kind               TEXT NOT NULL,
    target_id                 TEXT NOT NULL,
    generation                BIGINT NOT NULL,
    state                     TEXT NOT NULL,
    actor                     TEXT NOT NULL DEFAULT '{}',
    delegate                  TEXT NOT NULL DEFAULT '{}',
    reason                    TEXT NOT NULL DEFAULT '',
    attempt_id                TEXT NOT NULL DEFAULT '',
    runner_delivery           TEXT NOT NULL DEFAULT '{}',
    vm_delivery               TEXT NOT NULL DEFAULT '{}',
    origin                    TEXT NOT NULL DEFAULT 'flow',
    created_at                TIMESTAMPTZ NOT NULL,
    updated_at                TIMESTAMPTZ NOT NULL,
    released_at               TIMESTAMPTZ,
    released_by               TEXT NOT NULL DEFAULT '{}',
    released_delegate         TEXT NOT NULL DEFAULT '{}',
    UNIQUE (target_kind, target_id, generation)
);
-- At most one open hold per target.
CREATE UNIQUE INDEX holds_open_target ON holds (target_kind, target_id) WHERE state <> 'released';

-- +goose Down
DROP TABLE holds;
