-- +goose Up
-- 047_webhook_outbox.sql: outgoing Standard Webhooks (hold events) waiting
-- to be sent or kept as sent. webhook_id stays the same on every attempt.
CREATE TABLE webhook_outbox (
    seq             INTEGER PRIMARY KEY AUTOINCREMENT,
    webhook_id      TEXT NOT NULL,
    subscriber_id   TEXT NOT NULL,
    order_key       TEXT NOT NULL DEFAULT '',
    event_type      TEXT NOT NULL,
    body            BLOB NOT NULL,
    status          TEXT NOT NULL DEFAULT 'pending',
    attempts        INTEGER NOT NULL DEFAULT 0,
    next_attempt_at DATETIME NOT NULL,
    last_error      TEXT NOT NULL DEFAULT '',
    created_at      DATETIME NOT NULL,
    UNIQUE (subscriber_id, webhook_id)
);
CREATE INDEX webhook_outbox_pending ON webhook_outbox (status, subscriber_id, order_key, seq);

-- +goose Down
DROP TABLE webhook_outbox;
