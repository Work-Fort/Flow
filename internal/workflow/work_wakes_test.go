// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

type recordedWakes struct {
	mu   sync.Mutex
	list []WorkWake
}

func (r *recordedWakes) wake(_ context.Context, w WorkWake) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, w)
}

// take returns the wakes since the last call as "<agent> <event> <step>".
func (r *recordedWakes) take(s *Service) []string {
	s.WaitWorkWakes()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []string{}
	for _, w := range r.list {
		out = append(out, w.AgentID+" "+w.Event+" "+w.StepID)
	}
	r.list = nil
	return out
}

func newWakeFixture(t *testing.T, lead string) (*workerFixture, *recordedWakes) {
	t.Helper()
	f := newWorkCheckFixture(t, `{"worker_identity":"app-dev"}`, `{"combine_branch":"feat/x"}`)
	inst, err := f.store.GetInstance(t.Context(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.Lead = lead
	if err := f.store.UpdateInstance(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	rec := &recordedWakes{}
	f.svc.WithWorkWakes(rec.wake)
	return f, rec
}

func wantWakes(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s: wakes = %q, want %q", what, got, want)
	}
}

func TestWorkWakes_LeadAtReviewAndGate(t *testing.T) {
	f, rec := newWakeFixture(t, "app-lead")
	f.mustHandIn(t, TransitionRequest{ActorAgentID: "app-dev", CallerIDs: []string{"app-dev"}})
	f.svc.WaitWorkWakes()
	if p := rec.list[0].Prompt; !strings.Contains(p, "no longer at step stp_df_local_review (check with: flow items get wi_wk)") {
		t.Errorf("prompt = %q", p)
	}
	wantWakes(t, "hand-in", rec.take(f.svc), "app-lead review stp_df_local_review")
	f.transition(t, "trn_df_gate")
	wantWakes(t, "gate", rec.take(f.svc), "app-lead review stp_df_publish_gate")

	// Leaving the gate for a step without a review wakes nobody.
	if _, err := f.svc.RejectItem(t.Context(), RejectRequest{WorkItemID: "wi_wk", AgentID: "app-lead", Comment: "no"}); err != nil {
		t.Fatal(err)
	}
	wantWakes(t, "sent back", rec.take(f.svc))
}

func TestWorkWakes_LeadsOwnMoveAndNoLead(t *testing.T) {
	f, rec := newWakeFixture(t, "app-lead")
	f.mustHandIn(t, TransitionRequest{ActorAgentID: "app-lead", CallerIDs: []string{"app-lead"}})
	wantWakes(t, "lead's own move", rec.take(f.svc))

	f, rec = newWakeFixture(t, "")
	f.mustHandIn(t, TransitionRequest{})
	wantWakes(t, "no lead", rec.take(f.svc))
}

func TestWorkWakes_Assignment(t *testing.T) {
	f, rec := newWakeFixture(t, "app-lead")
	f.svc.WithPrincipals(staticPrincipals{{Kind: "user", Principal: "usr-1", Username: "kim"}, {Kind: "agent", Principal: "agt-1", Username: "helper"}})
	assign := func(who string) {
		t.Helper()
		if _, err := f.svc.PatchWorkItem(t.Context(), "wi_wk", &domain.WorkItemPatch{AssignedAgentID: &who}); err != nil {
			t.Fatal(err)
		}
	}
	assign("agt-1")
	wantWakes(t, "agent", rec.take(f.svc), "agt-1 assigned stp_df_in_progress")
	assign("agt-1")
	wantWakes(t, "same agent again", rec.take(f.svc))
	assign("usr-1")
	wantWakes(t, "person", rec.take(f.svc))
	assign("helper")
	wantWakes(t, "agent by username", rec.take(f.svc), "agt-1 assigned stp_df_in_progress")
	assign("app-dev")
	wantWakes(t, "the instance's worker", rec.take(f.svc))
	assign("")
	wantWakes(t, "nobody", rec.take(f.svc))
}

func TestWorkWakes_NewItems(t *testing.T) {
	f, rec := newWakeFixture(t, "app-lead")
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_g", Name: "g", Version: 1, Steps: []domain.Step{
		{ID: "stp_g", TemplateID: "tpl_g", Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}},
	}}))
	must(f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_g", TemplateID: "tpl_g", TemplateVersion: 1, TeamID: "t", Name: "gated", Lead: "gate-lead"}))
	for _, tc := range []struct {
		inst, step, assignee string
		want                 []string
	}{
		{"ins_wk", "stp_df_triage", "", nil},
		{"ins_wk", "stp_df_triage", "helper", []string{"helper assigned stp_df_triage"}},
		{"ins_wk", "stp_df_triage", "app-lead", []string{"app-lead assigned stp_df_triage"}},
		{"ins_g", "stp_g", "gate-lead", []string{"gate-lead review stp_g"}},
		{"ins_g", "stp_g", "helper", []string{"gate-lead review stp_g", "helper assigned stp_g"}},
	} {
		w := &domain.WorkItem{ID: newID("wi"), InstanceID: tc.inst, Title: "x", CurrentStepID: tc.step, AssignedAgentID: tc.assignee}
		must(f.store.CreateWorkItem(ctx, w))
		f.svc.ItemCreated(ctx, w)
		wantWakes(t, tc.inst+" "+tc.assignee, rec.take(f.svc), tc.want...)
	}

	// A schedule's run wakes its own agent.
	must(f.svc.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_s1", InstanceID: "ins_wk", Title: "s", AssignedAgentID: "helper"}, "helper"))
	wantWakes(t, "schedule's agent", rec.take(f.svc))
	must(f.svc.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_s2", InstanceID: "ins_wk", Title: "s", AssignedAgentID: "other"}, "helper"))
	wantWakes(t, "another assignee", rec.take(f.svc), "other assigned stp_df_triage")
}

func TestInstanceLeadWarning(t *testing.T) {
	f, _ := newWakeFixture(t, "")
	inst, err := f.store.GetInstance(t.Context(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	if w := f.svc.InstanceLeadWarning(t.Context(), inst); !strings.Contains(w, "Local Review") || !strings.Contains(w, "--lead") {
		t.Errorf("warning = %q", w)
	}
	inst.Lead = "app-lead"
	if w := f.svc.InstanceLeadWarning(t.Context(), inst); w != "" {
		t.Errorf("warning with a lead = %q", w)
	}
}

func TestRunsWorkers(t *testing.T) {
	f := newWorkCheckFixture(t, `{"worker_identity":"app-dev","routing_agent":"app-router"}`, `{}`)
	for agent, want := range map[string]bool{"app-dev": true, "App-Dev": true, "app-router": true, "app-lead": false} {
		if got, err := f.svc.RunsWorkers(t.Context(), agent); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", agent, got, err, want)
		}
	}
}
