-- +goose Up
-- 031_rules.sql: instance rules and the instances allowed to add items to an
-- instance (rules_json, accepts_items_from_json), and rule_runs, the
-- generalisation of release_hook_deliveries: one row per (instance, rule,
-- event), so a rule runs at most once per trigger event. Existing release hook
-- deliveries become runs of the built-in release_hook rule, so releases they
-- handled never queue a second item. release_hook_deliveries is kept as is.
ALTER TABLE workflow_instances ADD COLUMN rules_json TEXT NOT NULL DEFAULT '';
ALTER TABLE workflow_instances ADD COLUMN accepts_items_from_json TEXT NOT NULL DEFAULT '';
CREATE TABLE rule_runs (
    instance_id   TEXT NOT NULL,
    rule_key      TEXT NOT NULL,
    event_id      TEXT NOT NULL,
    trigger_name  TEXT NOT NULL DEFAULT '',
    status        TEXT NOT NULL,
    attempts      INTEGER NOT NULL DEFAULT 0,
    error         TEXT NOT NULL DEFAULT '',
    depth         INTEGER NOT NULL DEFAULT 1,
    item_ids_json TEXT NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (instance_id, rule_key, event_id)
);
CREATE INDEX idx_rule_runs_instance_created ON rule_runs(instance_id, created_at);
INSERT INTO rule_runs (instance_id, rule_key, event_id, trigger_name, status, attempts, error, depth, item_ids_json, created_at, updated_at)
SELECT instance_id, 'release_hook', event_id, 'upstream.release.ready',
       CASE status WHEN 'queued' THEN 'succeeded' ELSE status END,
       attempts, error, 1, '', created_at, updated_at
FROM release_hook_deliveries;

-- +goose Down
DROP INDEX idx_rule_runs_instance_created;
DROP TABLE rule_runs;
ALTER TABLE workflow_instances DROP COLUMN accepts_items_from_json;
ALTER TABLE workflow_instances DROP COLUMN rules_json;
