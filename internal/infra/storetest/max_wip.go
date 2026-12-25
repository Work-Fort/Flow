// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunProtected checks that the protected mark of templates and instances
// round-trips, and that only SetProtected changes it.
func RunProtected(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	on, off := true, false
	want := func(when string, tpl, inst bool) {
		t.Helper()
		gotT, err := s.GetTemplate(ctx, "tpl_p")
		must(t, err)
		listT, err := s.ListTemplates(ctx)
		must(t, err)
		gotI, err := s.GetInstance(ctx, "ins_p")
		must(t, err)
		listI, err := s.ListInstances(ctx, "t")
		must(t, err)
		if gotT.Protected != tpl || gotI.Protected != inst || len(listI) != 1 || listI[0].Protected != inst {
			t.Errorf("%s: template %v, instance %v, listed %v; want %v, %v", when, gotT.Protected, gotI.Protected, listI, tpl, inst)
		}
		for _, x := range listT {
			if x.Protected != (x.ID == "tpl_p" && tpl) {
				t.Errorf("%s: template %s is listed as protected = %v", when, x.ID, x.Protected)
			}
		}
	}
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_p", Name: "p", Version: 1, Protected: true}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_p", TemplateID: "tpl_p", TemplateVersion: 1, TeamID: "t", Name: "p", Protected: true}))
	want("created", true, true)

	// A stale writer does not clear the mark.
	tpl := &domain.WorkflowTemplate{ID: "tpl_p", Name: "p2", Version: 1}
	inst := &domain.WorkflowInstance{ID: "ins_p", Name: "p2", Status: domain.InstanceStatusActive}
	must(t, s.UpdateTemplate(ctx, tpl))
	must(t, s.UpdateInstance(ctx, inst))
	want("updated", true, true)
	tpl.SetProtected, inst.SetProtected = &off, &off
	must(t, s.UpdateTemplate(ctx, tpl))
	must(t, s.UpdateInstance(ctx, inst))
	want("cleared", false, false)
	inst.SetProtected = &on
	must(t, s.UpdateInstance(ctx, inst))
	want("set", false, true)
}

// RunMaxWIP checks that an instance's max_wip round-trips and that concurrent
// starts never exceed it.
func RunMaxWIP(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	step := func(key string, pos int) domain.Step {
		return domain.Step{ID: "stp_w_" + key, TemplateID: "tpl_w", Key: key, Name: key, Type: domain.StepTypeTask, Position: pos}
	}
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_w", Name: "w", Version: 1,
		Steps: []domain.Step{step("todo", 0), step("doing", 1), step("check", 2), step("done", 3)}}))
	inst := &domain.WorkflowInstance{ID: "ins_w", TemplateID: "tpl_w", TemplateVersion: 1, TeamID: "t", Name: "w", MaxWIP: 2}
	must(t, s.CreateInstance(ctx, inst))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_w2", TemplateID: "tpl_w", TemplateVersion: 1, TeamID: "t", Name: "w2"}))
	wantMax := func(want int) {
		t.Helper()
		got, err := s.GetInstance(ctx, "ins_w")
		must(t, err)
		list, err := s.ListInstances(ctx, "t")
		must(t, err)
		listed := -1
		for _, i := range list {
			if i.ID == "ins_w" {
				listed = i.MaxWIP
			}
		}
		if got.MaxWIP != want || listed != want {
			t.Errorf("max_wip = %d, listed %d, want %d", got.MaxWIP, listed, want)
		}
	}
	wantMax(2)
	inst.MaxWIP = -1
	if err := s.UpdateInstance(ctx, inst); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("negative max_wip: %v, want ErrValidation", err)
	}
	wantMax(2)

	const items = 8
	move := func(id, from, to string) error {
		p := &domain.WorkItemPatch{CurrentStepID: &to, ExpectedStepID: &from}
		if from == "stp_w_todo" {
			p.MaxWIP = &domain.MaxWIPCheck{InstanceID: "ins_w", InactiveStepIDs: []string{"stp_w_done", "stp_w_todo"}}
		}
		_, err := s.PatchWorkItem(ctx, id, p)
		return err
	}
	for i := range items {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: fmt.Sprintf("wi_w%d", i), InstanceID: "ins_w", Title: "w", CurrentStepID: "stp_w_todo"}))
	}
	// Active items of other instances don't count.
	must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_other", InstanceID: "ins_w2", Title: "o", CurrentStepID: "stp_w_doing"}))
	startAll := func() {
		t.Helper()
		var wg sync.WaitGroup
		errs := make([]error, items)
		for i := range items {
			wg.Go(func() { errs[i] = move(fmt.Sprintf("wi_w%d", i), "stp_w_todo", "stp_w_doing") })
		}
		wg.Wait()
		for i, err := range errs {
			if err != nil && !errors.Is(err, domain.ErrMaxWIP) && !errors.Is(err, domain.ErrStaleWrite) {
				t.Errorf("start %d: %v", i, err)
			}
		}
	}
	at := func(step string) []*domain.WorkItem {
		t.Helper()
		got, err := s.ListWorkItems(ctx, "ins_w", step, "", "")
		must(t, err)
		return got
	}
	startAll()
	doing := at("stp_w_doing")
	if len(doing) != 2 {
		t.Fatalf("active after concurrent starts = %d, want 2", len(doing))
	}
	// Past the first active step an item still counts.
	must(t, move(doing[0].ID, "stp_w_doing", "stp_w_check"))
	waiting := at("stp_w_todo")[0].ID
	if err := move(waiting, "stp_w_todo", "stp_w_doing"); !errors.Is(err, domain.ErrMaxWIP) || !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("start at the limit: %v, want ErrMaxWIP", err)
	}
	must(t, move(doing[0].ID, "stp_w_check", "stp_w_done"))
	must(t, move(waiting, "stp_w_todo", "stp_w_doing"))

	inst.MaxWIP = 0
	must(t, s.UpdateInstance(ctx, inst))
	wantMax(0)
	startAll()
	if n := len(at("stp_w_todo")); n != 0 {
		t.Errorf("%d items not started without a limit", n)
	}
}
