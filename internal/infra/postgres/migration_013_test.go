// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"context"
	"database/sql"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/postgres"
	"github.com/Work-Fort/Flow/internal/infra/storetest"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestMigration013_UpgradesExistingDualForgeTemplate checks that a template
// seeded before the hand-in check existed gains it on the next start.
func TestMigration013_UpgradesExistingDualForgeTemplate(t *testing.T) {
	ctx := context.Background()
	if err := workflow.SeedBuiltinTemplates(ctx, openTestStore(t)); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range append(slices.Clone(storetest.ForgetMilestones),
		`DELETE FROM integration_hooks WHERE id = 'ih_df_require_commits'`,
		// Later migrations run again too, so undo what they created.
		`DROP TABLE worker_spawn_queue`,
		`ALTER TABLE work_items DROP COLUMN approved_commit`,
		`DROP INDEX workflow_instances_key_idx`,
		`DROP INDEX workflow_templates_key_idx`,
		`DROP INDEX vocabularies_key_idx`,
		`DROP INDEX projects_key_idx`,
		`ALTER TABLE workflow_instances DROP COLUMN key`,
		`ALTER TABLE workflow_templates DROP COLUMN key`,
		`ALTER TABLE vocabularies DROP COLUMN key`,
		`ALTER TABLE projects DROP COLUMN key`,
		`DROP TABLE sent_back_commits`,
		`DROP TABLE worker_logs`,
		`DROP TABLE release_hook_deliveries`,
		`DROP TABLE nexus_jobs`,
		`DROP TABLE nexus_webhook_events`,
		`DROP TABLE agent_wakes`,
		`DROP TABLE schedules`,
		`DROP TABLE local_settings`,
		`DROP TABLE agent_providers`,
		`DROP TABLE agent_network`,
		`ALTER TABLE worker_teardowns DROP COLUMN keep_workspace`,
		`DELETE FROM goose_db_version WHERE version_id >= 13`,
	) {
		if _, err := db.Exec(storetest.UndoSQL(db, q)); err != nil {
			t.Fatal(err)
		}
	}

	s, err := postgres.Open(dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetTemplate(ctx, workflow.BuiltinDualForgeSDLCTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, h := range got.IntegrationHooks {
		if h.TransitionID == "trn_df_review" && h.Action == "require_commits" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("require_commits hooks = %d, want 1 in %+v", n, got.IntegrationHooks)
	}
}
