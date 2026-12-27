-- +goose Up
-- 066_instance_policies.sql: what may leave the fort, and who may merge, for
-- each instance. Two separate policies: neither implies the other. No row: no
-- policy was ever set (revision 0).
CREATE TABLE instance_publication_policies (
    instance_id TEXT PRIMARY KEY REFERENCES workflow_instances(id) ON DELETE CASCADE,
    revision    BIGINT NOT NULL,
    -- workfort.flow.v1.PublicationPolicy as ProtoJSON
    policy      TEXT NOT NULL
);
CREATE TABLE instance_merge_policies (
    instance_id  TEXT PRIMARY KEY REFERENCES workflow_instances(id) ON DELETE CASCADE,
    revision     BIGINT NOT NULL,
    -- number of a workfort.common.v1.MergePolicy
    merge_policy INTEGER NOT NULL
);

-- +goose Down
DROP TABLE instance_merge_policies;
DROP TABLE instance_publication_policies;
