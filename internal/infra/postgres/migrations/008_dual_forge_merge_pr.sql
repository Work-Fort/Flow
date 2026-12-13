-- +goose Up
-- 008_dual_forge_merge_pr.sql (PostgreSQL)
-- Additively upgrades an already-seeded builtin dual-forge-sdlc template with
-- the optional server-side merge transition (trn_df_merge) and its merge_pr +
-- close_issue hooks. Fresh databases get these from SeedBuiltinTemplates;
-- existing ones cannot be re-seeded because UpdateTemplate replaces steps that
-- live work items reference. No-op when the builtin template is absent.

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_merge', 'tpl_builtin_dual_forge_sdlc', 'merge', 'Merge GitHub PR (Flow-held credentials)',
       'stp_df_github_pr_open', 'stp_df_done', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_github_pr_open' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_done' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_merge'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'merge'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_merge_pr', 'tpl_builtin_dual_forge_sdlc', 'trn_df_merge', 'on_transition', 'github', 'merge_pr', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_merge' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_merge_pr');

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_merge_close_issue', 'tpl_builtin_dual_forge_sdlc', 'trn_df_merge', 'on_transition', 'github', 'close_issue', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_merge' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_merge_close_issue');

-- +goose Down
DELETE FROM integration_hooks WHERE id IN ('ih_df_merge_pr', 'ih_df_merge_close_issue');
DELETE FROM transitions WHERE id = 'trn_df_merge'
  AND NOT EXISTS (SELECT 1 FROM transition_history WHERE transition_id = 'trn_df_merge');
