-- +goose Up
-- 034_notifications.sql: the notification stream of
-- GET /v1/notifications/subscribe. A row is a notification to a principal
-- (recipient_principal) or to the holders of a gate's approver role
-- (target_role), or a dismiss of the notifications of a channel (the work
-- item ID) up to up_to_id. dismissed_at marks notifications dismissed for
-- all of their recipients, so fresh subscribers skip them.
CREATE TABLE notifications (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    kind                TEXT NOT NULL,
    recipient_principal TEXT NOT NULL DEFAULT '',
    target_role         TEXT NOT NULL DEFAULT '',
    project_id          TEXT NOT NULL DEFAULT '',
    instance_id         TEXT NOT NULL DEFAULT '',
    work_item_id        TEXT NOT NULL,
    channel             TEXT NOT NULL,
    title               TEXT NOT NULL DEFAULT '',
    body                TEXT NOT NULL DEFAULT '',
    urgency             TEXT NOT NULL DEFAULT '',
    route               TEXT NOT NULL DEFAULT '',
    action              TEXT NOT NULL DEFAULT '',
    step_id             TEXT NOT NULL DEFAULT '',
    up_to_id            BIGINT NOT NULL DEFAULT 0,
    sent_at             DATETIME NOT NULL,
    dismissed_at        DATETIME NULL
);
CREATE INDEX idx_notifications_work_item ON notifications(work_item_id, kind, dismissed_at);
CREATE INDEX idx_notifications_active ON notifications(kind, dismissed_at, id);

-- +goose Down
DROP INDEX idx_notifications_active;
DROP INDEX idx_notifications_work_item;
DROP TABLE notifications;
