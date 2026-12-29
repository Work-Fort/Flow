-- +goose Up
-- 075_push.sql: wake-only push for mobile devices (workfort.flow.v1/push_api.proto).
-- The one key with which this Flow signs its wakes for the push relay. The first
-- use makes it. It has its own table so that nothing that lists settings can
-- show it.
CREATE TABLE push_sender_key (
    singleton  INTEGER PRIMARY KEY CHECK (singleton = 1),
    key_id     TEXT NOT NULL,
    seed       TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL
);

-- Devices to wake for a person (issuer and subject of their sign-in).
-- wake_token (relay) and endpoint_url (UnifiedPush) are secrets. username,
-- project and groups_json are from the person's latest sign-in.
CREATE TABLE push_registrations (
    issuer          TEXT NOT NULL,
    subject         TEXT NOT NULL,
    registration_id TEXT NOT NULL,
    username        TEXT NOT NULL DEFAULT '',
    project         TEXT NOT NULL DEFAULT '',
    groups_json     TEXT NOT NULL DEFAULT '[]',
    generation      BIGINT NOT NULL,
    transport       TEXT NOT NULL CHECK (transport IN ('relay', 'unifiedpush')),
    wake_token      TEXT,
    endpoint_url    TEXT,
    device_label    TEXT NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ NOT NULL,
    expires_at      TIMESTAMPTZ,
    -- When the relay refused wake_token; no wakes are sent with it since.
    suspended_at    TIMESTAMPTZ,
    -- The last notification that an accepted wake stands for.
    woken_id        BIGINT NOT NULL DEFAULT 0,
    -- The wake under way: its Idempotency-Key and the last notification that it
    -- stands for.
    wake_key        TEXT NOT NULL DEFAULT '',
    wake_up_to      BIGINT NOT NULL DEFAULT 0,
    PRIMARY KEY (issuer, subject, registration_id),
    CHECK ((transport = 'relay' AND wake_token IS NOT NULL AND endpoint_url IS NULL)
        OR (transport = 'unifiedpush' AND endpoint_url IS NOT NULL AND wake_token IS NULL))
);

-- +goose Down
DROP TABLE push_registrations;
DROP TABLE push_sender_key;
