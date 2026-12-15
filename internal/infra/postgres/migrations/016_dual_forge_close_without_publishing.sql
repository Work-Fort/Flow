-- +goose Up
-- 016_dual_forge_close_without_publishing.sql (PostgreSQL)
-- Adds the "Close Without Publishing" transitions to an already-seeded builtin
-- dual-forge-sdlc template, each with the hook that marks it. The hook is added
-- in the same step as its transition: an unmarked one could be picked when the
-- publish gate is approved. Fresh databases get them from SeedBuiltinTemplates.
-- No-op when the builtin template is absent.

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_triage_close', 'tpl_builtin_dual_forge_sdlc', 'close_triage', 'Close Without Publishing',
       'stp_df_triage', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_triage' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_triage_close'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'close_triage'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_triage_close', 'tpl_builtin_dual_forge_sdlc', 'trn_df_triage_close', 'on_transition', 'flow', 'close_without_publishing', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_triage_close' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_triage_close');

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_review_close', 'tpl_builtin_dual_forge_sdlc', 'close_local_review', 'Close Without Publishing',
       'stp_df_local_review', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_local_review' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review_close'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'close_local_review'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_review_close', 'tpl_builtin_dual_forge_sdlc', 'trn_df_review_close', 'on_transition', 'flow', 'close_without_publishing', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review_close' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_review_close');

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_gate_close', 'tpl_builtin_dual_forge_sdlc', 'close_publish_gate', 'Close Without Publishing',
       'stp_df_publish_gate', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_publish_gate' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_gate_close'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'close_publish_gate'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_gate_close', 'tpl_builtin_dual_forge_sdlc', 'trn_df_gate_close', 'on_transition', 'flow', 'close_without_publishing', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_gate_close' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_gate_close');

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_pr_close', 'tpl_builtin_dual_forge_sdlc', 'close_github_pr_open', 'Close Without Publishing',
       'stp_df_github_pr_open', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_github_pr_open' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_pr_close'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'close_github_pr_open'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_pr_close', 'tpl_builtin_dual_forge_sdlc', 'trn_df_pr_close', 'on_transition', 'flow', 'close_without_publishing', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_pr_close' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_pr_close');

-- +goose Down
-- A transition that history refers to must stay, and then so must its mark.
DELETE FROM integration_hooks WHERE action = 'close_without_publishing'
  AND transition_id IN ('trn_df_triage_close', 'trn_df_review_close', 'trn_df_gate_close', 'trn_df_pr_close')
  AND transition_id NOT IN (SELECT transition_id FROM transition_history);
DELETE FROM transitions WHERE id IN ('trn_df_triage_close', 'trn_df_review_close', 'trn_df_gate_close', 'trn_df_pr_close')
  AND id NOT IN (SELECT transition_id FROM transition_history);
