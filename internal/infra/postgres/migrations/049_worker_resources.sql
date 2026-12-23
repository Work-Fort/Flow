-- +goose Up
-- 049_worker_resources.sql: which instances and projects own the Nexus shares
-- and drives that workers use. A resource without owners was imported and may
-- not be used until somebody assigns it. worker_resource_import has a row once
-- the owners of an existing installation were imported.
CREATE TABLE worker_resources (
    kind       TEXT NOT NULL,
    name       TEXT NOT NULL,
    updated_by TEXT NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (kind, name)
);

CREATE TABLE worker_resource_owners (
    kind       TEXT NOT NULL,
    name       TEXT NOT NULL,
    owner_kind TEXT NOT NULL CHECK (owner_kind IN ('instance', 'project')),
    owner_id   TEXT NOT NULL,
    PRIMARY KEY (kind, name, owner_kind, owner_id),
    FOREIGN KEY (kind, name) REFERENCES worker_resources (kind, name) ON DELETE CASCADE
);

CREATE TABLE worker_resource_import (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    imported_at TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE worker_resource_import;
DROP TABLE worker_resource_owners;
DROP TABLE worker_resources;
