// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestMigration013_UpgradesExistingDualForgeTemplate checks that a template
// seeded before the hand-in check existed gains it, and others do not.
func TestMigration013_UpgradesExistingDualForgeTemplate(t *testing.T) {
	ctx := context.Background()
	s, err := Open(filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for tid, trn := range map[string]string{"tpl_builtin_dual_forge_sdlc": "trn_df_review", "tpl_other": "trn_other"} {
		if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
			ID: tid, Name: tid, Version: 1,
			Steps: []domain.Step{
				{ID: tid + "_a", TemplateID: tid, Key: "in_progress", Name: "A", Type: domain.StepTypeTask},
				{ID: tid + "_b", TemplateID: tid, Key: "local_review", Name: "B", Type: domain.StepTypeTask, Position: 1},
			},
			Transitions: []domain.Transition{{ID: trn, TemplateID: tid, Key: "request_local_review", Name: "R", FromStepID: tid + "_a", ToStepID: tid + "_b"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := goose.DownTo(s.db, "migrations", 12); err != nil {
		t.Fatal(err)
	}
	if err := goose.Up(s.db, "migrations"); err != nil {
		t.Fatal(err)
	}

	got, err := s.GetTemplate(ctx, "tpl_builtin_dual_forge_sdlc")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.IntegrationHooks) != 1 || got.IntegrationHooks[0].TransitionID != "trn_df_review" || got.IntegrationHooks[0].Action != "require_commits" {
		t.Errorf("hooks = %+v", got.IntegrationHooks)
	}
	other, err := s.GetTemplate(ctx, "tpl_other")
	if err != nil {
		t.Fatal(err)
	}
	if len(other.IntegrationHooks) != 0 {
		t.Errorf("unrelated template gained hooks: %+v", other.IntegrationHooks)
	}
}
