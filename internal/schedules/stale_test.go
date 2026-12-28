// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/schedules"
)

func (e *itemEnv) workWake(t *testing.T, event, item, step string) string {
	t.Helper()
	wctx, err := structpb.NewStruct(map[string]any{"event": event, "work_item_id": item, "step_id": step})
	if err != nil {
		t.Fatal(err)
	}
	w, err := e.svc.EnqueueWorkWake(context.Background(), &flowv1.AgentWake{AgentId: "lead", Prompt: "look", Context: wctx})
	if err != nil {
		t.Fatal(err)
	}
	return w.WakeID
}

func (e *itemEnv) wantPending(t *testing.T, what string, want ...string) {
	t.Helper()
	list, err := e.svc.PendingWakes(context.Background(), "lead", 0, e.clock())
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, w := range list {
		got = append(got, w.WakeID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: pending = %v, want %v", what, got, want)
	}
}

func (e *itemEnv) addItem(t *testing.T, id, step string) *domain.WorkItem {
	t.Helper()
	w := &domain.WorkItem{ID: id, InstanceID: "ins", Title: id, CurrentStepID: step}
	if err := e.store.CreateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	return w
}

func (e *itemEnv) moveTo(t *testing.T, w *domain.WorkItem, step string) {
	t.Helper()
	w.CurrentStepID = step
	if err := e.store.UpdateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
}

func TestPendingWakes_DropsReviewsThatAreOver(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	item := e.addItem(t, "wi_1", "stp_review")
	review := e.workWake(t, domain.WorkWakeReview, "wi_1", "stp_review")
	assigned := e.workWake(t, domain.WorkWakeAssigned, "wi_1", "stp_review")
	e.wantPending(t, "at the step", review, assigned)

	e.moveTo(t, item, "stp_sched")
	e.wantPending(t, "left the step", assigned)
	if w, err := e.store.GetAgentWake(context.Background(), review); err != nil || w.AckedAt == nil {
		t.Errorf("dropped wake = %+v, %v; want it acknowledged", w, err)
	}

	// Queued only after the item had moved on, and for an item that is gone.
	e.workWake(t, domain.WorkWakeReview, "wi_1", "stp_review")
	e.workWake(t, domain.WorkWakeReview, "wi_gone", "stp_review")
	e.wantPending(t, "late and gone", assigned)
}

// unreadable fails to read work items.
type unreadable struct{ schedules.WorkItems }

func (unreadable) GetWorkItem(context.Context, string) (*domain.WorkItem, error) {
	return nil, errors.New("database is away")
}

func TestPendingWakes_KeepsWakeOfUnreadableItem(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	e.svc = schedules.New(schedules.Config{Evaluators: evaluators.New(), Store: e.store, Now: e.clock, Items: unreadable{}})
	e.wantPending(t, "unreadable", e.workWake(t, domain.WorkWakeReview, "wi_1", "stp_review"))
}

func TestStart_NotForAReviewThatIsOver(t *testing.T) {
	w := answers(domain.WakeStatusHeld, domain.WakeStatusWaking)
	e := newItemEnv(t, schedules.Config{Waker: w}, nil)
	item := e.addItem(t, "wi_1", "stp_review")
	e.workWake(t, domain.WorkWakeReview, "wi_1", "stp_review")
	se := &startEnv{e.env, w}
	se.want(t, "held", 1)
	if needed, _, err := e.svc.StartNeeded(context.Background(), "lead"); err != nil || !needed {
		t.Fatalf("needed = %v, %v", needed, err)
	}
	e.moveTo(t, item, "stp_sched")
	se.later(10 * time.Minute)
	se.want(t, "the review is over", 1)
	if needed, _, err := e.svc.StartNeeded(context.Background(), "lead"); err != nil || needed {
		t.Fatalf("needed after the review = %v, %v", needed, err)
	}
}
