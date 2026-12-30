-- +goose Up
-- 081_runtime_settings.sql: what an operator can change while Flow runs. One row.
CREATE TABLE runtime_settings (
    id                          INTEGER PRIMARY KEY CHECK (id = 1),
    -- set by the seed and never cleared: only this decides whether the startup
    -- flags still count, never the values
    initialized                 BOOLEAN NOT NULL,
    saved_revision              BIGINT NOT NULL CHECK (saved_revision > 0),
    auto_switch                 TEXT NOT NULL CHECK (auto_switch IN ('off', 'dry-run', 'on')),
    wake_controller             BOOLEAN NOT NULL,
    advertise_notification_path BOOLEAN NOT NULL,
    updated_at                  TIMESTAMPTZ NOT NULL,
    -- empty for the seed
    updated_by                  TEXT NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE runtime_settings;
