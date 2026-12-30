-- +goose Up
-- 083_nexus_settings.sql: the defaults of workers and the Nexus servers join the
-- runtime settings, and the servers get approvals. Never a secret or a host path.
ALTER TABLE runtime_settings ADD COLUMN nexus_vm_image TEXT NOT NULL DEFAULT '';
ALTER TABLE runtime_settings ADD COLUMN nexus_network TEXT NOT NULL DEFAULT '';
-- the lists are JSON arrays
ALTER TABLE runtime_settings ADD COLUMN nexus_worker_shares TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runtime_settings ADD COLUMN nexus_urls TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runtime_settings ADD COLUMN default_nexus_jobs_url TEXT NOT NULL DEFAULT '';
ALTER TABLE runtime_settings ADD COLUMN scoped_nexus_jobs_urls TEXT NOT NULL DEFAULT '[]';
ALTER TABLE runtime_settings ADD COLUMN nexus_webhook_subscriptions TEXT NOT NULL DEFAULT '[]';
-- like initialized, for the settings above: a database from before them imports
-- their flags once
ALTER TABLE runtime_settings ADD COLUMN nexus_initialized BOOLEAN NOT NULL DEFAULT FALSE;

-- The revision of nexus_origins. One row, stored by the same seed.
CREATE TABLE nexus_origins_state (
    id         INTEGER PRIMARY KEY CHECK (id = 1),
    revision   BIGINT NOT NULL CHECK (revision > 0),
    updated_at TIMESTAMPTZ NOT NULL,
    -- empty for the seed
    updated_by TEXT NOT NULL DEFAULT ''
);
-- Which server may get which credential for what. credential and purpose have the
-- numbers of workfort.flow.v1.NexusCredential and NexusPurpose.
CREATE TABLE nexus_origins (
    url        TEXT NOT NULL,
    purpose    INTEGER NOT NULL CHECK (purpose BETWEEN 1 AND 3),
    credential INTEGER NOT NULL CHECK (credential BETWEEN 1 AND 5),
    PRIMARY KEY (url, purpose, credential)
);

-- The webhook subscription that the events of a job have to come from; empty while
-- Flow doesn't know it.
ALTER TABLE nexus_jobs ADD COLUMN webhook_subscription_id TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE nexus_jobs DROP COLUMN webhook_subscription_id;
DROP TABLE nexus_origins;
DROP TABLE nexus_origins_state;
ALTER TABLE runtime_settings DROP COLUMN nexus_initialized;
ALTER TABLE runtime_settings DROP COLUMN nexus_webhook_subscriptions;
ALTER TABLE runtime_settings DROP COLUMN scoped_nexus_jobs_urls;
ALTER TABLE runtime_settings DROP COLUMN default_nexus_jobs_url;
ALTER TABLE runtime_settings DROP COLUMN nexus_urls;
ALTER TABLE runtime_settings DROP COLUMN nexus_worker_shares;
ALTER TABLE runtime_settings DROP COLUMN nexus_network;
ALTER TABLE runtime_settings DROP COLUMN nexus_vm_image;
