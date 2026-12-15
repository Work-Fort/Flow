-- +goose Up
-- 013_dual_forge_require_commits.sql (PostgreSQL)
-- Opts an already-seeded builtin dual-forge-sdlc template into the hand-in
-- check: trn_df_review is refused while the item's branch has no commits.
-- Fresh databases get the hook from SeedBuiltinTemplates. No-op when the
-- builtin template is absent.

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_require_commits', 'tpl_builtin_dual_forge_sdlc', 'trn_df_review', 'on_transition', 'combine', 'require_commits', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_require_commits');

-- +goose Down
DELETE FROM integration_hooks WHERE id = 'ih_df_require_commits';
