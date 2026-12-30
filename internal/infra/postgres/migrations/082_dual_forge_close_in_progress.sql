-- +goose Up
-- 082_dual_forge_close_in_progress.sql (PostgreSQL)
-- Adds "Close Without Publishing" from in_progress to an already-seeded builtin
-- dual-forge-sdlc template, with the hook that marks it (see 016). Fresh
-- databases get both from SeedBuiltinTemplates. Skipped when the ID or the key
-- exists. No-op when the builtin template is absent.

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_progress_close', 'tpl_builtin_dual_forge_sdlc', 'close_in_progress', 'Close Without Publishing',
       'stp_df_in_progress', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_in_progress' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_progress_close'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'close_in_progress'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_progress_close', 'tpl_builtin_dual_forge_sdlc', 'trn_df_progress_close', 'on_transition', 'flow', 'close_without_publishing', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_progress_close' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_progress_close');

-- +goose Down
-- A transition that history refers to must stay, and then so must its mark.
DELETE FROM integration_hooks WHERE action = 'close_without_publishing'
  AND transition_id = 'trn_df_progress_close'
  AND transition_id NOT IN (SELECT transition_id FROM transition_history);
DELETE FROM transitions WHERE id = 'trn_df_progress_close'
  AND id NOT IN (SELECT transition_id FROM transition_history);
