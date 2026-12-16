// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkerLogs runs the WorkerLogStore contract tests.
func RunWorkerLogs(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_work", TemplateID: "tpl", Key: "work", Name: "W", Type: domain.StepTypeTask},
			{ID: "stp_done", TemplateID: "tpl", Key: "done", Name: "D", Type: domain.StepTypeTask, Position: 1},
		},
		Transitions: []domain.Transition{{ID: "trn", TemplateID: "tpl", Key: "finish", Name: "F", FromStepID: "stp_work", ToStepID: "stp_done"}},
	}))
	must(s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}))
	now := domain.NormalizeTimestamp(time.Now())
	put := func(id, tail string) {
		t.Helper()
		must(s.PutWorkerLog(ctx, &domain.WorkerLog{WorkItemID: id, SpawnEventID: "ae_1", Tail: tail, SavedAt: now}))
	}
	exists := func(id string) bool {
		t.Helper()
		_, err := s.GetWorkerLog(ctx, id)
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	// Each item was last moved at that time, whatever was edited since.
	for id, it := range map[string]struct {
		step  string
		moved time.Time
	}{
		"wi_open": {"stp_work", now.Add(-48 * time.Hour)},
		"wi_old":  {"stp_done", now.Add(-48 * time.Hour)},
		"wi_new":  {"stp_done", now.Add(-time.Hour)},
	} {
		must(s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: id, CurrentStepID: it.step}))
		must(s.RecordTransition(ctx, &domain.TransitionHistory{ID: "th_" + id, WorkItemID: id, FromStepID: "stp_work", ToStepID: it.step, TransitionID: "trn", TriggeredBy: "a", Timestamp: it.moved}))
		if exists(id) {
			t.Fatalf("%s has a log already", id)
		}
		put(id, "first")
	}

	must(s.PutWorkerLog(ctx, &domain.WorkerLog{WorkItemID: "wi_open", SpawnEventID: "ae_2", Error: "boom", SavedAt: now.Add(time.Minute)}))
	if l, err := s.GetWorkerLog(ctx, "wi_open"); err != nil || l.WorkItemID != "wi_open" || l.SpawnEventID != "ae_2" || l.Tail != "" || l.Error != "boom" || !l.SavedAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("after replace = %+v, %v", l, err)
	}

	if n, err := s.PruneWorkerLogs(ctx, now.Add(-24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("pruned %d, %v; want 1", n, err)
	}
	if exists("wi_old") || !exists("wi_new") || !exists("wi_open") {
		t.Fatalf("after prune: old %v, new %v, open %v", exists("wi_old"), exists("wi_new"), exists("wi_open"))
	}
	for range 2 { // deleting a missing log is fine
		must(s.DeleteWorkerLog(ctx, "wi_new"))
	}
	if exists("wi_new") {
		t.Fatal("log not deleted")
	}
	if err := s.PutWorkerLog(ctx, &domain.WorkerLog{WorkItemID: "wi_none", SavedAt: now}); err == nil {
		t.Fatal("saved the log of an item that does not exist")
	}
}
