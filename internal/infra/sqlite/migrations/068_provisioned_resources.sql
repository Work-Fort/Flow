-- +goose Up
-- 068_provisioned_resources.sql: the projects and instances that provisioning
-- runs created (workfort.flow.v1/project_provisioning.proto), so that a cancelled
-- run can remove those that nobody used or changed. The row goes with its
-- resource. Triggers keep it, since they see every change.
CREATE TABLE provisioned_resources (
    -- 'project' or 'instance'
    kind            TEXT NOT NULL,
    id              TEXT NOT NULL,
    hive_project_id TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    -- authenticated caller, and the run it named
    caller          TEXT NOT NULL,
    run_id          TEXT NOT NULL,
    -- from 1, one more with each change
    revision        BIGINT NOT NULL,
    -- set by the first use, and never cleared
    used            BOOLEAN NOT NULL DEFAULT FALSE,
    -- auto_start of the instance as JSON, kept back until the run succeeded
    held_auto_start TEXT NOT NULL DEFAULT '',
    -- RuntimeDefaults as ProtoJSON: names only, never a secret
    runtime         TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (kind, id),
    UNIQUE (kind, hive_project_id)
);
-- The keyed calls that took effect. They outlive their resource.
CREATE TABLE provisioning_operations (
    caller          TEXT NOT NULL,
    actor_issuer    TEXT NOT NULL,
    actor_subject   TEXT NOT NULL,
    team_id         TEXT NOT NULL,
    operation       TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    request_hash    TEXT NOT NULL,
    resource_id     TEXT NOT NULL,
    -- revision of the resource when it was created
    revision        BIGINT NOT NULL,
    -- the original answer as ProtoJSON
    response        TEXT NOT NULL,
    created_at      TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (caller, actor_issuer, actor_subject, team_id, operation, idempotency_key)
);
-- +goose StatementBegin
CREATE TRIGGER prov_project_update AFTER UPDATE ON projects BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'project' AND id = NEW.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_project_delete AFTER DELETE ON projects BEGIN
    DELETE FROM provisioned_resources WHERE kind = 'project' AND id = OLD.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_bot_insert AFTER INSERT ON bots BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'project' AND id = NEW.project_id AND NOT used;
END;
-- +goose StatementEnd
-- An instance of the same run is no use of the project yet.
-- +goose StatementBegin
CREATE TRIGGER prov_instance_insert AFTER INSERT ON workflow_instances BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'project' AND id = NEW.project_id AND NOT used
        AND NOT EXISTS (SELECT 1 FROM provisioned_resources i WHERE i.kind = 'instance' AND i.id = NEW.id
            AND i.run_id = provisioned_resources.run_id AND i.caller = provisioned_resources.caller AND i.team_id = provisioned_resources.team_id);
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_instance_update AFTER UPDATE ON workflow_instances BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_instance_move AFTER UPDATE OF project_id ON workflow_instances WHEN OLD.project_id IS NOT NEW.project_id BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'project' AND id = OLD.project_id AND NOT used;
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'project' AND id = NEW.project_id AND NOT used;
END;
-- +goose StatementEnd
-- Conditional cleanup removes the row before its instance: any other removal
-- means that the project was used.
-- +goose StatementBegin
CREATE TRIGGER prov_instance_delete AFTER DELETE ON workflow_instances BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'project' AND id = OLD.project_id AND NOT used
        AND EXISTS (SELECT 1 FROM provisioned_resources i WHERE i.kind = 'instance' AND i.id = OLD.id);
    DELETE FROM provisioned_resources WHERE kind = 'instance' AND id = OLD.id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_item_insert AFTER INSERT ON work_items BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'instance' AND id = NEW.instance_id AND NOT used;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_item_move AFTER UPDATE OF instance_id ON work_items BEGIN
    UPDATE provisioned_resources SET used = TRUE WHERE kind = 'instance' AND id = NEW.instance_id AND NOT used;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_config_insert AFTER INSERT ON integration_configs BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_config_update AFTER UPDATE ON integration_configs BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_config_delete AFTER DELETE ON integration_configs BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = OLD.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_publication_insert AFTER INSERT ON instance_publication_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_publication_update AFTER UPDATE ON instance_publication_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_publication_delete AFTER DELETE ON instance_publication_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = OLD.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_merge_insert AFTER INSERT ON instance_merge_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_merge_update AFTER UPDATE ON instance_merge_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = NEW.instance_id;
END;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE TRIGGER prov_merge_delete AFTER DELETE ON instance_merge_policies BEGIN
    UPDATE provisioned_resources SET revision = revision + 1 WHERE kind = 'instance' AND id = OLD.instance_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER prov_merge_delete;
DROP TRIGGER prov_merge_update;
DROP TRIGGER prov_merge_insert;
DROP TRIGGER prov_publication_delete;
DROP TRIGGER prov_publication_update;
DROP TRIGGER prov_publication_insert;
DROP TRIGGER prov_config_delete;
DROP TRIGGER prov_config_update;
DROP TRIGGER prov_config_insert;
DROP TRIGGER prov_item_move;
DROP TRIGGER prov_item_insert;
DROP TRIGGER prov_instance_delete;
DROP TRIGGER prov_instance_move;
DROP TRIGGER prov_instance_update;
DROP TRIGGER prov_instance_insert;
DROP TRIGGER prov_bot_insert;
DROP TRIGGER prov_project_delete;
DROP TRIGGER prov_project_update;
DROP TABLE provisioning_operations;
DROP TABLE provisioned_resources;
