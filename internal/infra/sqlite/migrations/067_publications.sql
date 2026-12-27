-- +goose Up
-- 067_publications.sql: the publication of a work item's change, the operations
-- on the forge that Combine does for it, and the revocations that Combine has
-- to confirm. Times are Unix milliseconds.
CREATE TABLE work_item_publications (
    work_item_id     TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    -- changes with every write
    version          BIGINT NOT NULL,
    provider         TEXT NOT NULL,
    upstream_repo_id TEXT NOT NULL,
    -- NULL until the pull request was opened
    pr_number        BIGINT,
    -- workfort.flow.v1.WorkItemPublication as ProtoJSON
    publication      TEXT NOT NULL,
    UNIQUE (provider, upstream_repo_id, pr_number)
);
CREATE TABLE publication_operations (
    -- WorkflowActionContext.action_id and the idempotency key at Combine
    action_id    TEXT PRIMARY KEY,
    work_item_id TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    instance_id  TEXT NOT NULL,
    -- 'push', 'pull_request' or 'merge'
    kind         TEXT NOT NULL,
    -- 'started', 'succeeded', 'failed' or 'unknown'
    state        TEXT NOT NULL,
    -- Combine's ID of the operation, once known
    operation_id TEXT NOT NULL,
    -- the exact request as ProtoJSON, sent again as it is
    request      TEXT NOT NULL,
    detail       TEXT NOT NULL,
    created_at   BIGINT NOT NULL,
    updated_at   BIGINT NOT NULL
);
-- No foreign key: a revocation outlives the instance it was made for.
CREATE TABLE publication_revocations (
    instance_id     TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    -- the key for Combine, the same for every try
    combine_key     TEXT NOT NULL,
    grant_id        TEXT NOT NULL,
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    -- empty until they could be looked up
    team_id         TEXT NOT NULL,
    repo_id         TEXT NOT NULL,
    accepted_at     BIGINT NOT NULL,
    -- NULL until Combine confirmed it
    confirmed_at    BIGINT,
    PRIMARY KEY (instance_id, idempotency_key)
);

-- +goose Down
DROP TABLE publication_revocations;
DROP TABLE publication_operations;
DROP TABLE work_item_publications;
