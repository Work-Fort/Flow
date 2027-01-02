-- +goose Up
-- 096_human_action_blocked.sql (PostgreSQL)
-- Adds the step Blocked after Open, with its transitions and their hooks, to an
-- already-seeded builtin human-action template. Fresh databases get them from
-- SeedBuiltinTemplates. Items stay where they are. Each part is skipped when its
-- ID or key exists. No-op when the builtin template is absent.

UPDATE steps SET position = position + 1
WHERE template_id = 'tpl_builtin_human_action'
  AND position > (SELECT o.position FROM steps o WHERE o.id = 'stp_ha_open' AND o.template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' OR (template_id = 'tpl_builtin_human_action' AND key = 'blocked'));

INSERT INTO steps (id, template_id, key, name, type, position)
SELECT 'stp_ha_blocked', 'tpl_builtin_human_action', 'blocked', 'Blocked', 'task', o.position + 1
FROM steps o
WHERE o.id = 'stp_ha_open' AND o.template_id = 'tpl_builtin_human_action'
  AND NOT EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' OR (template_id = 'tpl_builtin_human_action' AND key = 'blocked'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_ha_block', 'tpl_builtin_human_action', 'block', 'Block',
       'stp_ha_open', 'stp_ha_blocked', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_open' AND template_id = 'tpl_builtin_human_action')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_block'
                  OR (template_id = 'tpl_builtin_human_action' AND key = 'block'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_ha_unblock', 'tpl_builtin_human_action', 'unblock', 'Unblock',
       'stp_ha_blocked', 'stp_ha_open', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' AND template_id = 'tpl_builtin_human_action')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_open' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_unblock'
                  OR (template_id = 'tpl_builtin_human_action' AND key = 'unblock'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_ha_blocked_complete', 'tpl_builtin_human_action', 'complete_blocked', 'Complete',
       'stp_ha_blocked', 'stp_ha_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' AND template_id = 'tpl_builtin_human_action')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_done' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_blocked_complete'
                  OR (template_id = 'tpl_builtin_human_action' AND key = 'complete_blocked'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_ha_blocked_decline', 'tpl_builtin_human_action', 'decline_blocked', 'Decline',
       'stp_ha_blocked', 'stp_ha_declined', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_blocked' AND template_id = 'tpl_builtin_human_action')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_ha_declined' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_blocked_decline'
                  OR (template_id = 'tpl_builtin_human_action' AND key = 'decline_blocked'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_ha_block_reason', 'tpl_builtin_human_action', 'trn_ha_block', 'on_transition', 'flow', 'require_reason',
       '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_block' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_ha_block_reason');

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_ha_notify_blocked', 'tpl_builtin_human_action', 'trn_ha_block', 'on_transition', 'chat', 'post_message',
       '{"mention_field":"requester","template":"Human action {{item.id}} blocked: {{item.title}}\n\nReason: {{transition.reason}}"}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_block' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_ha_notify_blocked');

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_ha_notify_unblocked', 'tpl_builtin_human_action', 'trn_ha_unblock', 'on_transition', 'chat', 'post_message',
       '{"mention_field":"assigned_agent_id","template":"Human action {{item.id}} unblocked: {{item.title}}"}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_unblock' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_ha_notify_unblocked');

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_ha_notify_blocked_complete', 'tpl_builtin_human_action', 'trn_ha_blocked_complete', 'on_transition', 'chat', 'post_message',
       '{"mention_field":"requester","template":"Human action {{item.id}} completed: {{item.title}}{{if item.fields.response}}\n\nResponse: {{item.fields.response}}{{end}}"}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_blocked_complete' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_ha_notify_blocked_complete');

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_ha_notify_blocked_decline', 'tpl_builtin_human_action', 'trn_ha_blocked_decline', 'on_transition', 'chat', 'post_message',
       '{"mention_field":"requester","template":"Human action {{item.id}} declined: {{item.title}}{{if item.fields.response}}\n\nResponse: {{item.fields.response}}{{end}}"}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_ha_blocked_decline' AND template_id = 'tpl_builtin_human_action')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_ha_notify_blocked_decline');

-- +goose Down
-- A transition that history refers to must stay, and then so must its hooks; so
-- must the step while anything refers to it.
DELETE FROM integration_hooks WHERE transition_id IN ('trn_ha_block', 'trn_ha_unblock', 'trn_ha_blocked_complete', 'trn_ha_blocked_decline')
  AND transition_id NOT IN (SELECT transition_id FROM transition_history);
DELETE FROM transitions WHERE id IN ('trn_ha_block', 'trn_ha_unblock', 'trn_ha_blocked_complete', 'trn_ha_blocked_decline')
  AND id NOT IN (SELECT transition_id FROM transition_history);
DELETE FROM steps WHERE id = 'stp_ha_blocked'
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE from_step_id = 'stp_ha_blocked' OR to_step_id = 'stp_ha_blocked')
  AND NOT EXISTS (SELECT 1 FROM transition_history WHERE from_step_id = 'stp_ha_blocked' OR to_step_id = 'stp_ha_blocked')
  AND NOT EXISTS (SELECT 1 FROM work_items WHERE current_step_id = 'stp_ha_blocked');
