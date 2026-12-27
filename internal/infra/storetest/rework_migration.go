// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"cmp"
	"context"
	"database/sql"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// RunReworkMigration checks migration 040: a database seeded before the
// pull request rework and return-to-triage transitions existed ends up with the
// same dual-forge-sdlc template as a fresh one, also when the migration runs
// twice, and it leaves alone a transition whose key is taken.
func RunReworkMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	template := func(s domain.Store) *domain.WorkflowTemplate {
		t.Helper()
		tmpl, err := s.GetTemplate(ctx, workflow.BuiltinDualForgeSDLCTemplateID)
		if err != nil {
			t.Fatal(err)
		}
		tmpl.CreatedAt, tmpl.UpdatedAt = time.Time{}, time.Time{}
		slices.SortFunc(tmpl.IntegrationHooks, func(a, b domain.IntegrationHook) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(tmpl.Transitions, func(a, b domain.Transition) int { return cmp.Compare(a.ID, b.ID) })
		return tmpl
	}
	const added = `('trn_df_pr_rework', 'trn_df_review_rework', 'trn_df_requeue', 'trn_df_review_requeue')`

	fresh := open(t)
	if err := workflow.SeedBuiltinTemplates(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	want := template(fresh)
	var marks int
	for _, h := range want.IntegrationHooks {
		if h.Action == "rework_open_pr" && h.TransitionID == "trn_df_pr_rework" {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("fresh template has %d rework marks, want 1", marks)
	}
	var reviewMarks int
	for _, h := range want.IntegrationHooks {
		if h.Action == "rework_from_review" && h.TransitionID == "trn_df_review_rework" {
			reviewMarks++
		}
	}
	if reviewMarks != 1 {
		t.Fatalf("fresh template has %d review rework marks, want 1", reviewMarks)
	}

	// Migrations 041 to 065 run again with 040, and create their tables.
	forgetLater := func() {
		for _, q := range forgetSince063 { // 063 to 065
			exec(UndoSQL(db, q))
		}
		for _, tbl := range []string{"worker_runs", "worker_trace_events", "worker_trace_attempts", "worker_trace_policies", "external_item_edits", "holds", "hold_attempts", "webhook_outbox", "gate_subject_actions", "gate_subjects", "worker_resource_import", "worker_resource_owners", "worker_resources", "pending_agent_wakes", "user_preferences", "pr_mergers"} {
			exec(`DROP TABLE IF EXISTS ` + tbl)
		}
		exec(`ALTER TABLE transition_history DROP COLUMN report`)                // 045
		exec(`ALTER TABLE workflow_instances DROP COLUMN lead`)                  // 050
		exec(`ALTER TABLE workflow_instances DROP COLUMN max_wip`)               // 060
		exec(`ALTER TABLE worker_spawn_queue DROP COLUMN readmitted_candidates`) // 062
		exec(`ALTER TABLE policy_revisions DROP COLUMN rolled_back_from`)        // 053
		exec(`ALTER TABLE policy_revisions DROP COLUMN document`)                // 053
		exec(`ALTER TABLE work_items DROP COLUMN tags`)                          // 054
		exec(`DROP INDEX idx_rule_runs_id`)                                      // 057
		exec(`ALTER TABLE rule_runs DROP COLUMN state_json`)
		exec(`ALTER TABLE rule_runs DROP COLUMN retries`)
		exec(`ALTER TABLE rule_runs DROP COLUMN warnings_json`)
		exec(`ALTER TABLE rule_runs DROP COLUMN id`)
		exec(`ALTER TABLE worker_teardowns DROP COLUMN save_work`) // 056
		exec(`DROP INDEX idx_nexus_jobs_idempotency_key`)          // 058
		for _, c := range []string{"steps DROP COLUMN approval_subject_json", "nexus_jobs DROP COLUMN commit_sha", "nexus_jobs DROP COLUMN sink_receipt",
			"approvals DROP COLUMN approver_kind", "approvals DROP COLUMN approver_principal", "approvals DROP COLUMN subject_id", "approvals DROP COLUMN subject_digest", // 048
			"nexus_jobs DROP COLUMN owner", "nexus_jobs DROP COLUMN owner_kind", "transition_history DROP COLUMN principal", "transition_history DROP COLUMN principal_kind", // 055
			"nexus_jobs DROP COLUMN worker_run", "nexus_jobs DROP COLUMN profile", "nexus_jobs DROP COLUMN idempotency_key", "nexus_jobs DROP COLUMN request_hash"} { // 058
			exec(`ALTER TABLE ` + c)
		}
	}
	// A database seeded before the transitions existed.
	forget := func() {
		forgetLater()
		exec(`DROP TABLE IF EXISTS pr_reworks`)
		exec(`DELETE FROM integration_hooks WHERE transition_id IN ` + added)
		exec(`DELETE FROM transitions WHERE id IN ` + added)
		exec(`DELETE FROM goose_db_version WHERE version_id >= 40`)
	}
	forget()
	upgraded := open(t)
	if got := template(upgraded); !reflect.DeepEqual(got, want) {
		t.Errorf("upgraded template = %+v\nwant %+v", got, want)
	}

	// The table of rework records exists after the migration.
	if _, err := db.Exec(`SELECT work_item_id, head_sha, reason, recorded_at FROM pr_reworks`); err != nil {
		t.Errorf("pr_reworks after the migration: %v", err)
	}

	// Running it again changes nothing.
	forgetLater()
	exec(`DELETE FROM goose_db_version WHERE version_id >= 40`)
	if got := template(open(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("template after running the migration twice = %+v\nwant %+v", got, want)
	}

	// A transition that already has the key stays as it is, and gets no mark.
	forget()
	exec(`INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id, guard, required_role_id)
		VALUES ('trn_custom', 'tpl_builtin_dual_forge_sdlc', 'requeue', 'Mine', 'stp_df_in_progress', 'stp_df_triage', '', '')`)
	got := template(open(t))
	var names []string
	for _, tr := range got.Transitions {
		if tr.Key == "requeue" {
			names = append(names, tr.Name)
		}
	}
	if !slices.Equal(names, []string{"Mine"}) {
		t.Errorf("transitions with key requeue after the migration = %v, want only the existing one", names)
	}
}
