-- +goose Up
-- 084_setup_grants.sql: opt-in setup grants for newly created teams
-- (workfort/common/v1/delegation_opt_in.proto). Off until an administrator enables
-- a rule. Permissions given by hand stay in the policy and are never stored here.

-- One row. Its revision counts the changes of any rule, and every change of the
-- tables below locks it first.
CREATE TABLE setup_grant_state (
    id       INTEGER PRIMARY KEY CHECK (id = 1),
    revision BIGINT NOT NULL CHECK (revision >= 0)
);
INSERT INTO setup_grant_state (id, revision) VALUES (1, 0);

CREATE TABLE setup_grant_rules (
    service_principal   TEXT COLLATE "C" NOT NULL CHECK (service_principal <> ''),
    operation           TEXT COLLATE "C" NOT NULL CHECK (operation <> ''),
    -- 1 enabled, 2 disabled, 3 suspended
    state               INTEGER NOT NULL CHECK (state IN (1, 2, 3)),
    -- the cutoff in Hive's team history, from the last time it was enabled
    directory_epoch     TEXT NOT NULL CHECK (directory_epoch <> ''),
    opt_in_after_seq    BIGINT NOT NULL CHECK (opt_in_after_seq >= 0),
    cutoff_digest       TEXT NOT NULL CHECK (cutoff_digest <> ''),
    suspension_reason   INTEGER NOT NULL DEFAULT 0,
    revision            BIGINT NOT NULL,
    updated_by_id       TEXT NOT NULL DEFAULT '',
    updated_by_username TEXT NOT NULL DEFAULT '',
    updated_by_kind     TEXT NOT NULL DEFAULT '',
    updated_by_issuer   TEXT NOT NULL DEFAULT '',
    updated_at          TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (service_principal, operation),
    CHECK ((state = 3) = (suspension_reason <> 0))
);

-- A revoked grant stays for good, so that nothing issues it again. That is also why
-- there is no foreign key to the rule.
CREATE TABLE setup_grants (
    service_principal   TEXT COLLATE "C" NOT NULL CHECK (service_principal <> ''),
    operation           TEXT COLLATE "C" NOT NULL CHECK (operation <> ''),
    team_id             TEXT COLLATE "C" NOT NULL CHECK (team_id <> ''),
    -- 1 active, 2 revoked
    state               INTEGER NOT NULL CHECK (state IN (1, 2)),
    rule_revision       BIGINT NOT NULL,
    issued_at           TIMESTAMPTZ NOT NULL,
    revoked_at          TIMESTAMPTZ,
    revoked_by_id       TEXT NOT NULL DEFAULT '',
    revoked_by_username TEXT NOT NULL DEFAULT '',
    revoked_by_kind     TEXT NOT NULL DEFAULT '',
    revoked_by_issuer   TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (service_principal, operation, team_id),
    CHECK ((state = 2) = (revoked_at IS NOT NULL))
);

-- The answers of saved changes, for repeated requests.
CREATE TABLE setup_grant_requests (
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    response        TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (actor_issuer, actor_subject, idempotency_key)
);

-- +goose Down
DROP TABLE setup_grant_requests;
DROP TABLE setup_grants;
DROP TABLE setup_grant_rules;
DROP TABLE setup_grant_state;
