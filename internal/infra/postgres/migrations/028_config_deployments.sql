-- +goose Up
-- 028_config_deployments.sql: provenance of objects deployed from config
-- files ("flow config apply"). A row marks a project, vocabulary, workflow
-- template or workflow instance as deployed from files; hand edits of a
-- marked object need policy:operate (or policy:super_admin). Rows are
-- removed with their object.
CREATE TABLE config_deployments (
    kind        TEXT NOT NULL CHECK (kind IN ('project', 'vocabulary', 'template', 'instance')),
    object_id   TEXT NOT NULL,
    deployed_at TIMESTAMPTZ NOT NULL,
    deployed_by TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (kind, object_id)
);

-- +goose Down
DROP TABLE config_deployments;
