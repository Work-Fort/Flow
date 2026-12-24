-- +goose Up
-- 061_worker_runs.sql: one record per started worker of a work item, kept for as
-- long as the item. Audit events, which the runs so far are read from, are
-- pruned by a project's retention.
CREATE TABLE worker_runs (
    id            TEXT PRIMARY KEY,
    work_item_id  TEXT NOT NULL REFERENCES work_items(id) ON DELETE CASCADE,
    instance_id   TEXT NOT NULL,
    vm_id         TEXT NOT NULL DEFAULT '',
    spawned_at    DATETIME NOT NULL,
    model         TEXT NOT NULL DEFAULT '',
    outcome       TEXT NOT NULL,
    ended_at      DATETIME,
    ended_by      TEXT NOT NULL DEFAULT '',
    transition_id TEXT NOT NULL DEFAULT '',
    exit_code     INTEGER,
    reason        TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_worker_runs_item ON worker_runs (work_item_id, spawned_at);

-- A run ends with the item's next event of these types. The end of a hand-in is
-- when the worker was removed, a few seconds after the item moved.
INSERT INTO worker_runs (id, work_item_id, instance_id, vm_id, spawned_at, model, outcome, ended_at, ended_by, transition_id, exit_code, reason)
SELECT r.id, r.item, r.workflow_id, COALESCE(json_extract(r.payload, '$.vm_id'), ''), r.occurred_at, COALESCE(json_extract(r.payload, '$.model'), ''),
    CASE
        WHEN r.end_type IS NULL THEN 'running'
        WHEN r.end_type IN ('worker_stopped', 'worker_restarted') THEN 'stopped'
        WHEN r.end_type IN ('worker_exited', 'worker_reaped') THEN
            CASE WHEN json_extract(r.end_payload, '$.exit_reason') IN ('max_duration', 'idle_timeout')
                OR json_extract(r.end_payload, '$.log_tail') LIKE '%adjutant-acp: worker: worker timeout (%'
                OR json_extract(r.end_payload, '$.log_tail') LIKE '%adjutant-acp: worker: turn idle timeout (%'
            THEN 'timeout' ELSE 'crashed' END
        WHEN r.end_type = 'worker_torn_down' AND COALESCE(json_extract(r.end_payload, '$.transition_id'), '') <> '' THEN
            CASE WHEN EXISTS (
                SELECT 1 FROM transitions t JOIN steps f ON f.id = t.from_step_id JOIN steps s ON s.id = t.to_step_id
                WHERE t.id = json_extract(r.end_payload, '$.transition_id') AND s.position < f.position
            ) THEN 'withdrawn' ELSE 'handed_in' END
        ELSE 'unknown'
    END,
    r.end_at,
    CASE WHEN r.end_type IN ('worker_stopped', 'worker_restarted') THEN r.end_agent ELSE '' END,
    CASE WHEN r.end_type = 'worker_torn_down' THEN COALESCE(json_extract(r.end_payload, '$.transition_id'), '') ELSE '' END,
    CASE WHEN r.end_type IN ('worker_exited', 'worker_reaped') THEN CAST(json_extract(r.end_payload, '$.exit_code') AS INTEGER) END,
    CASE WHEN r.end_type = 'worker_restarted' THEN 'restarted'
         WHEN r.end_type IN ('worker_exited', 'worker_reaped') THEN COALESCE(json_extract(r.end_payload, '$.exit_reason'), '')
         ELSE '' END
FROM (
    SELECT id, workflow_id, event_type, occurred_at, payload, item,
        LEAD(event_type) OVER w AS end_type, LEAD(occurred_at) OVER w AS end_at,
        LEAD(agent_id) OVER w AS end_agent, LEAD(payload) OVER w AS end_payload
    FROM (
        SELECT id, workflow_id, event_type, occurred_at, agent_id, payload, json_extract(payload, '$.work_item_id') AS item
        FROM audit_events
        WHERE event_type IN ('worker_spawned', 'worker_exited', 'worker_reaped', 'worker_stopped', 'worker_restarted', 'worker_torn_down')
    ) e
    WINDOW w AS (PARTITION BY item ORDER BY occurred_at, id)
) r
WHERE r.event_type = 'worker_spawned' AND r.item IN (SELECT id FROM work_items);

-- +goose Down
DROP TABLE worker_runs;
