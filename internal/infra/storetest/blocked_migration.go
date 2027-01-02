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

// RunBlockedMigration checks migration 096: a database seeded before the
// human-action template had its blocked step ends up with the same template as a
// fresh one, also when the migration runs twice, with its items where they were,
// and a step that has the key already stays the only one.
func RunBlockedMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	exec := func(query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	template := func(s domain.Store) *domain.WorkflowTemplate {
		t.Helper()
		tmpl, err := s.GetTemplate(ctx, workflow.BuiltinHumanActionTemplateID)
		must(t, err)
		tmpl.CreatedAt, tmpl.UpdatedAt = time.Time{}, time.Time{}
		slices.SortFunc(tmpl.Steps, func(a, b domain.Step) int { return cmp.Compare(a.Position, b.Position) })
		slices.SortFunc(tmpl.IntegrationHooks, func(a, b domain.IntegrationHook) int { return cmp.Compare(a.ID, b.ID) })
		slices.SortFunc(tmpl.Transitions, func(a, b domain.Transition) int { return cmp.Compare(a.ID, b.ID) })
		return tmpl
	}
	const added = `('trn_ha_block', 'trn_ha_unblock', 'trn_ha_blocked_complete', 'trn_ha_blocked_decline')`
	again := func() { exec(`DELETE FROM goose_db_version WHERE version_id >= 96`) }
	// A database seeded before the step existed.
	forget := func() {
		exec(`DELETE FROM integration_hooks WHERE transition_id IN ` + added)
		exec(`DELETE FROM transitions WHERE id IN ` + added)
		exec(`DELETE FROM steps WHERE id = 'stp_ha_blocked'`)
		exec(`UPDATE steps SET position = 1 WHERE id = 'stp_ha_done'`)
		exec(`UPDATE steps SET position = 2 WHERE id = 'stp_ha_declined'`)
		again()
	}

	s := open(t)
	must(t, workflow.SeedBuiltinTemplates(ctx, s))
	want := template(s)
	if len(want.Steps) != 4 || want.Steps[1].ID != domain.HumanActionBlockedStepID {
		t.Fatalf("fresh steps = %+v", want.Steps)
	}
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_bm", TemplateID: want.ID, TemplateVersion: 1, TeamID: "t", Name: "asks"}))
	steps := []string{"stp_ha_open", "stp_ha_done", "stp_ha_declined"}
	for _, step := range steps {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_" + step, InstanceID: "ins_bm", Title: step, CurrentStepID: step, Priority: domain.PriorityNormal}))
	}

	forget()
	s = open(t)
	must(t, workflow.SeedBuiltinTemplates(ctx, s))
	if got := template(s); !reflect.DeepEqual(got, want) {
		t.Errorf("upgraded template = %+v\nwant %+v", got, want)
	}
	for _, step := range steps {
		w, err := s.GetWorkItem(ctx, "wi_"+step)
		must(t, err)
		if w.CurrentStepID != step {
			t.Errorf("item at %s is at %s after the migration", step, w.CurrentStepID)
		}
	}

	again()
	if got := template(open(t)); !reflect.DeepEqual(got, want) {
		t.Errorf("template after running the migration twice = %+v\nwant %+v", got, want)
	}

	forget()
	exec(`INSERT INTO steps (id, template_id, key, name, type, position) VALUES ('stp_own', 'tpl_builtin_human_action', 'blocked', 'Mine', 'task', 3)`)
	got := template(open(t))
	if len(got.Steps) != 4 || got.Steps[3].ID != "stp_own" || got.Steps[1].ID != "stp_ha_done" || len(got.Transitions) != 2 {
		t.Errorf("template with its own blocked step = %+v", got)
	}
}
