-- +goose Up
-- 006_scoped_api_keys.sql (PostgreSQL)
-- Replaces Passport key column names on bots with generic scoped key columns
-- and adds Flow-managed scoped API keys (flk_*) in api_keys.

ALTER TABLE bots RENAME COLUMN passport_api_key_hash TO api_key_hash;
ALTER TABLE bots RENAME COLUMN passport_api_key_id TO api_key_id;
CREATE INDEX IF NOT EXISTS bots_api_key_hash_idx ON bots(api_key_hash);

CREATE TABLE IF NOT EXISTS api_keys (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    principal  TEXT NOT NULL,
    project    TEXT NOT NULL DEFAULT '',
    groups     JSONB NOT NULL DEFAULT '[]'::jsonb,
    key_hash   TEXT NOT NULL UNIQUE,
    expires_at TIMESTAMPTZ,
    revoked_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS api_keys;
DROP INDEX IF EXISTS bots_api_key_hash_idx;
ALTER TABLE bots RENAME COLUMN api_key_id TO passport_api_key_id;
ALTER TABLE bots RENAME COLUMN api_key_hash TO passport_api_key_hash;
