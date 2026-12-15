-- +goose Up
-- 017_local_settings.sql: settings a local-mode seed delivered. peers_json
-- holds plaintext admin keys that Flow sends to other services.
CREATE TABLE local_settings (
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    oidc_issuer    TEXT NOT NULL,
    oidc_jwks_url  TEXT NOT NULL,
    oidc_audience  TEXT NOT NULL,
    oidc_client_id TEXT NOT NULL DEFAULT '',
    peers_json     TEXT NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL
);

-- +goose Down
DROP TABLE local_settings;
