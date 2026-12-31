-- +goose Up
-- 085_fleet_pause.sql: Hive's pauses of the Fort and of teams.

-- One row: the pauses that Flow last knew, which count after a restart until Hive
-- answers.
CREATE TABLE fleet_pause (
    id    INTEGER PRIMARY KEY CHECK (id = 1),
    state TEXT NOT NULL
);

-- The workers whose VMs a pause holds. A hold in holds is independent of it.
CREATE TABLE worker_pause_holds (
    work_item_id  TEXT PRIMARY KEY,
    vm_id         TEXT NOT NULL,
    vm_generation BIGINT,
    nexus_hold_id TEXT NOT NULL DEFAULT '',
    vm_paused     BOOLEAN NOT NULL DEFAULT FALSE,
    created_at    TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE worker_pause_holds;
DROP TABLE fleet_pause;
