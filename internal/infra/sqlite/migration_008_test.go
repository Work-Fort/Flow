// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestMigration008_UpgradesExistingDualForgeTemplate simulates a database that
// seeded the builtin dual-forge-sdlc template before trn_df_merge existed, then
// re-applies migration 008 and checks the merge transition and hooks are added
// additively (and that re-applying is a no-op).
func TestMigration008_UpgradesExistingDualForgeTemplate(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	const tid = "tpl_builtin_dual_forge_sdlc"
	old := &domain.WorkflowTemplate{
		ID: tid, Name: "dual-forge-sdlc", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_df_github_pr_open", TemplateID: tid, Key: "github_pr_open", Name: "GitHub PR Open", Type: domain.StepTypeTask, Position: 4},
			{ID: "stp_df_done", TemplateID: tid, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 5},
		},
		Transitions: []domain.Transition{
			{ID: "trn_df_merge_close", TemplateID: tid, Key: "merge_close", Name: "Close on GitHub PR Merge", FromStepID: "stp_df_github_pr_open", ToStepID: "stp_df_done"},
		},
		IntegrationHooks: []domain.IntegrationHook{
			{ID: "ih_df_close_issue", TemplateID: tid, TransitionID: "trn_df_merge_close", Event: "on_transition", AdapterType: "github", Action: "close_issue", Config: json.RawMessage(`{}`)},
		},
	}
	if err := s.CreateTemplate(ctx, old); err != nil {
		t.Fatal(err)
	}

	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // second pass proves idempotency
		if err := goose.DownTo(s.db, "migrations", 7); err != nil {
			t.Fatalf("down to 7: %v", err)
		}
		if i == 1 {
			// Down removed the rows; re-add them so Up must skip duplicates.
			if _, err := s.db.ExecContext(ctx, `INSERT INTO transitions (id, template_id, key, name, from_step_id, to_step_id) VALUES ('trn_df_merge', ?, 'merge', 'Merge', 'stp_df_github_pr_open', 'stp_df_done')`, tid); err != nil {
				t.Fatal(err)
			}
		}
		if err := goose.UpTo(s.db, "migrations", 8); err != nil {
			t.Fatalf("up to 8: %v", err)
		}
	}
	// Restore the latest schema so the current store code can read rows.
	if err := goose.Up(s.db, "migrations"); err != nil {
		t.Fatalf("up to latest: %v", err)
	}

	got, err := s.GetTemplate(ctx, tid)
	if err != nil {
		t.Fatal(err)
	}
	merges := 0
	for _, tr := range got.Transitions {
		if tr.ID == "trn_df_merge" {
			merges++
			if tr.FromStepID != "stp_df_github_pr_open" || tr.ToStepID != "stp_df_done" || tr.Key != "merge" {
				t.Fatalf("unexpected trn_df_merge: %+v", tr)
			}
		}
	}
	if merges != 1 {
		t.Fatalf("trn_df_merge count = %d, want 1", merges)
	}
	actions := map[string]string{}
	for _, h := range got.IntegrationHooks {
		actions[h.ID] = h.TransitionID + ":" + h.Action
	}
	if actions["ih_df_merge_pr"] != "trn_df_merge:merge_pr" || actions["ih_df_merge_close_issue"] != "trn_df_merge:close_issue" {
		t.Fatalf("merge hooks missing: %v", actions)
	}
	if actions["ih_df_close_issue"] != "trn_df_merge_close:close_issue" {
		t.Fatalf("existing hook disturbed: %v", actions)
	}
}

// TestMigration008_NoBuiltinTemplateIsNoop checks fresh databases are untouched.
func TestMigration008_NoBuiltinTemplateIsNoop(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM transitions WHERE id = 'trn_df_merge'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expected no trn_df_merge on a fresh database, got %d", n)
	}
}
