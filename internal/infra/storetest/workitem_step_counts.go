// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkItemStepCounts runs the CountWorkItemsByStep contract tests against
// the store returned by open (a fresh, empty store per call).
func RunWorkItemStepCounts(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_cnt", Name: "tpl cnt", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_cnt_a", TemplateID: "tpl_cnt", Key: "a", Name: "A", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_cnt_b", TemplateID: "tpl_cnt", Key: "b", Name: "B", Type: domain.StepTypeTask, Position: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"ins_c1", "ins_c2", "ins_c3", "ins_empty"} {
		if err := s.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: id, TemplateID: "tpl_cnt", TemplateVersion: 1, TeamID: "team", Name: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, w := range []struct {
		id, instance, step string
		hours              int
	}{
		{"wi_c1", "ins_c1", "stp_cnt_a", 1},
		{"wi_c2", "ins_c1", "stp_cnt_a", 3},
		{"wi_c3", "ins_c1", "stp_cnt_a", 3}, // same time as wi_c2: still one row
		{"wi_c4", "ins_c1", "stp_cnt_b", 2},
		{"wi_c5", "ins_c2", "stp_cnt_a", 4},
		{"wi_c6", "ins_c3", "stp_cnt_a", 9}, // not asked for
	} {
		at := base.Add(time.Duration(w.hours) * time.Hour)
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{
			ID: w.id, InstanceID: w.instance, Title: w.id, CurrentStepID: w.step,
			Priority: domain.PriorityNormal, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.CountWorkItemsByStep(ctx, []string{"ins_c2", "ins_c1", "ins_empty", "ins_unknown"})
	if err != nil {
		t.Fatal(err)
	}
	want := []domain.WorkItemStepCount{
		{InstanceID: "ins_c1", StepID: "stp_cnt_a", Count: 3, LastUpdatedAt: base.Add(3 * time.Hour)},
		{InstanceID: "ins_c1", StepID: "stp_cnt_b", Count: 1, LastUpdatedAt: base.Add(2 * time.Hour)},
		{InstanceID: "ins_c2", StepID: "stp_cnt_a", Count: 1, LastUpdatedAt: base.Add(4 * time.Hour)},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i, w := range want {
		g := got[i]
		if g.InstanceID != w.InstanceID || g.StepID != w.StepID || g.Count != w.Count || !g.LastUpdatedAt.Equal(w.LastUpdatedAt) {
			t.Errorf("row %d = %+v, want %+v", i, g, w)
		}
	}

	if got, err := s.CountWorkItemsByStep(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("no instances: got %+v, %v", got, err)
	}
}
