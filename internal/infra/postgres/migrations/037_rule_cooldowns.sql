-- +goose Up
-- 037_rule_cooldowns.sql: when each instance rule with a cooldown last fired
-- for each subject (a work item ID, or "" for none), in Unix milliseconds.
CREATE TABLE rule_cooldowns (
    instance_id TEXT NOT NULL,
    rule_key    TEXT NOT NULL,
    subject     TEXT NOT NULL,
    fired_at_ms BIGINT NOT NULL,
    PRIMARY KEY (instance_id, rule_key, subject)
);

-- +goose Down
DROP TABLE rule_cooldowns;
