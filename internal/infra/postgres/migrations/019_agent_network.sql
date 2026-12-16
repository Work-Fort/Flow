-- +goose Up
-- 019_agent_network.sql: the network settings of local mode, at most one row.
-- The proxy URLs may hold plaintext passwords, because workers need them.
CREATE TABLE agent_network (
    id          INTEGER PRIMARY KEY CHECK (id = 1),
    http_proxy  TEXT NOT NULL DEFAULT '',
    https_proxy TEXT NOT NULL DEFAULT '',
    no_proxy    TEXT NOT NULL DEFAULT '',
    ca_bundle   TEXT NOT NULL DEFAULT ''
);

-- +goose Down
DROP TABLE agent_network;
