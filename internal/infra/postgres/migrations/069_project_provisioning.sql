-- +goose Up
-- 069_project_provisioning.sql: plans and runs that set up projects. They belong
-- to a person and need no board. Times are Unix milliseconds. No secret is ever
-- part of a plan or a run.
CREATE TABLE provisioning_plans (
    id            TEXT PRIMARY KEY,
    actor_issuer  TEXT NOT NULL,
    actor_subject TEXT NOT NULL,
    team_id       TEXT NOT NULL,
    choices_hash  TEXT NOT NULL,
    audience_hash TEXT NOT NULL,
    expires_at    BIGINT NOT NULL,
    -- the run that used the plan up, or empty
    run_id        TEXT NOT NULL DEFAULT '',
    -- workfort.flow.v1.PlanProjectResponse as ProtoJSON
    plan          TEXT NOT NULL
);
CREATE TABLE provisioning_runs (
    id                TEXT PRIMARY KEY,
    plan_id           TEXT NOT NULL UNIQUE REFERENCES provisioning_plans(id),
    client_request_id TEXT NOT NULL,
    actor_issuer      TEXT NOT NULL,
    actor_subject     TEXT NOT NULL,
    team_id           TEXT NOT NULL,
    created_at        BIGINT NOT NULL,
    final             BOOLEAN NOT NULL DEFAULT FALSE,
    -- changes with every write, to detect concurrent ones
    version           BIGINT NOT NULL,
    record            TEXT NOT NULL,
    UNIQUE (actor_issuer, actor_subject, client_request_id)
);
CREATE INDEX idx_provisioning_runs_actor ON provisioning_runs (actor_issuer, actor_subject, created_at, id);
CREATE INDEX idx_provisioning_runs_open ON provisioning_runs (final, created_at);

-- +goose Down
DROP TABLE provisioning_runs;
DROP TABLE provisioning_plans;
