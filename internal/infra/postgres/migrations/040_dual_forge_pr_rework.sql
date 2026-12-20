-- +goose Up
-- 040_dual_forge_pr_rework.sql (PostgreSQL)
-- Adds "Send Back for Rework" (github_pr_open -> in_progress, marked by the
-- rework_open_pr hook) and the two "Return to Triage" transitions to an
-- already-seeded builtin dual-forge-sdlc template. Fresh databases get them from
-- SeedBuiltinTemplates. Skipped when the ID or the key exists, and for custom
-- templates. No-op when the builtin template is absent.

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_pr_rework', 'tpl_builtin_dual_forge_sdlc', 'rework_github_pr_open', 'Send Back for Rework',
       'stp_df_github_pr_open', 'stp_df_in_progress', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_github_pr_open' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_in_progress' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_pr_rework'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'rework_github_pr_open'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_pr_rework', 'tpl_builtin_dual_forge_sdlc', 'trn_df_pr_rework', 'on_transition', 'flow', 'rework_open_pr', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_pr_rework' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_pr_rework');

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_requeue', 'tpl_builtin_dual_forge_sdlc', 'requeue', 'Return to Triage',
       'stp_df_in_progress', 'stp_df_triage', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_in_progress' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_triage' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_requeue'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'requeue'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_review_requeue', 'tpl_builtin_dual_forge_sdlc', 'review_requeue', 'Return to Triage',
       'stp_df_local_review', 'stp_df_triage', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_local_review' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_triage' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review_requeue'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'review_requeue'));

INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
SELECT 'trn_df_review_rework', 'tpl_builtin_dual_forge_sdlc', 'review_rework', 'Send Back from Local Review',
       'stp_df_local_review', 'stp_df_in_progress', '', ''
WHERE EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_local_review' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND EXISTS (SELECT 1 FROM steps WHERE id = 'stp_df_in_progress' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review_rework'
                  OR (template_id = 'tpl_builtin_dual_forge_sdlc' AND key = 'review_rework'));

INSERT INTO integration_hooks (id, template_id, transition_id, event, adapter_type, action, config)
SELECT 'ih_df_review_rework', 'tpl_builtin_dual_forge_sdlc', 'trn_df_review_rework', 'on_transition', 'flow', 'rework_from_review', '{}'
WHERE EXISTS (SELECT 1 FROM transitions WHERE id = 'trn_df_review_rework' AND template_id = 'tpl_builtin_dual_forge_sdlc')
  AND NOT EXISTS (SELECT 1 FROM integration_hooks WHERE id = 'ih_df_review_rework');

-- The rework of an item whose pull request is open. It lives outside
-- work_items.fields because clients can write those.
CREATE TABLE IF NOT EXISTS pr_reworks (
    work_item_id TEXT PRIMARY KEY REFERENCES work_items(id) ON DELETE CASCADE,
    head_sha     TEXT NOT NULL,
    reason       TEXT NOT NULL,
    recorded_at  TIMESTAMPTZ NOT NULL
);

-- +goose Down
-- A transition that history refers to must stay, and then so must its mark.
DROP TABLE IF EXISTS pr_reworks;
DELETE FROM integration_hooks WHERE transition_id IN ('trn_df_pr_rework', 'trn_df_review_rework')
  AND transition_id NOT IN (SELECT transition_id FROM transition_history);
DELETE FROM transitions WHERE id IN ('trn_df_pr_rework', 'trn_df_review_rework', 'trn_df_requeue', 'trn_df_review_requeue')
  AND id NOT IN (SELECT transition_id FROM transition_history);
