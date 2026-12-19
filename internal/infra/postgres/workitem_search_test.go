// SPDX-License-Identifier: Apache-2.0
package postgres_test

import (
	"context"
	"database/sql"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A row whose fields text is empty does not break sort=due_asc.
func TestWorkItemSearch_DueSortEmptyFields(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_due", Name: "due", Version: 1,
		Steps: []domain.Step{{ID: "stp_due", TemplateID: "tpl_due", Key: "a", Name: "A", Type: domain.StepTypeTask}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_due", TemplateID: "tpl_due", TemplateVersion: 1, TeamID: "team", Name: "due"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"wi_due_empty", "wi_due_set"} {
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_due", Title: id, CurrentStepID: "stp_due", Priority: domain.PriorityNormal}); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("pgx", dsn(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`UPDATE work_items SET fields = '' WHERE id = 'wi_due_empty'`,
		`UPDATE work_items SET fields = '{"due_at":"2026-12-24T00:00:00Z"}' WHERE id = 'wi_due_set'`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	got, err := s.SearchWorkItems(ctx, domain.WorkItemSearchFilter{InstanceIDs: []string{"ins_due"}, Sort: domain.SortDueAsc, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "wi_due_set" || got[1].ID != "wi_due_empty" {
		t.Errorf("order = %v", got)
	}
}
