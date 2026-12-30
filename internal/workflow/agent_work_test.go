// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"encoding/json"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestAgentHasWork(t *testing.T) {
	f, _ := newWakeFixture(t, "app-lead")
	ctx := t.Context()
	f.svc.WithPrincipals(staticPrincipals{
		{Kind: "agent", Principal: "agt-1", Username: "helper"}, {Kind: "agent", Principal: "agt-lead", Username: "app-lead"}})
	want := func(what, agent string, want bool) {
		t.Helper()
		got, err := f.svc.AgentHasWork(ctx, agent)
		if err != nil || got != want {
			t.Errorf("%s: AgentHasWork(%s) = %v, %v; want %v", what, agent, got, err, want)
		}
	}
	set := func(step, assignee, fields string) {
		t.Helper()
		w, err := f.store.GetWorkItem(ctx, "wi_wk")
		if err != nil {
			t.Fatal(err)
		}
		w.CurrentStepID, w.AssignedAgentID, w.Fields = step, assignee, json.RawMessage(fields)
		if err := f.store.UpdateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}

	set("stp_df_in_progress", "", `{}`)
	want("a worker's item", "agt-lead", false)
	want("nothing assigned", "agt-1", false)
	set("stp_df_in_progress", "helper", `{}`)
	want("assigned by username", "agt-1", true)
	want("somebody else's item", "agt-lead", false)
	set("stp_df_triage", "agt-1", `{}`)
	want("assigned, not started", "agt-1", false)
	set("stp_df_in_progress", "agt-1", `{"waiting_on_human":true}`)
	want("assigned, waits for a person", "agt-1", false)

	for _, step := range []string{"stp_df_local_review", "stp_df_publish_gate"} {
		set(step, "", `{}`)
		want("review at "+step, "agt-lead", true)
		want("review at "+step, "agt-1", false)
	}
	if err := f.store.CreateGateCard(ctx, &domain.GateCard{ID: "gc_1", WorkItemID: "wi_wk", InstanceID: "ins_wk",
		StepID: "stp_df_publish_gate", Channel: "app", QuestionMessageID: 1, Question: "Publish?", Status: domain.GateCardOpen}); err != nil {
		t.Fatal(err)
	}
	want("a person was asked", "agt-lead", false)

	tmpl, err := f.store.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
	if err != nil {
		t.Fatal(err)
	}
	for step := range finalSteps(tmpl) {
		set(step, "agt-1", `{}`)
		want("done", "agt-1", false)
		want("done", "agt-lead", false)
	}
}

func TestAgentHasWork_InactiveInstance(t *testing.T) {
	f, _ := newWakeFixture(t, "app-lead")
	ctx := t.Context()
	f.mustHandIn(t, TransitionRequest{})
	if got, err := f.svc.AgentHasWork(ctx, "app-lead"); err != nil || !got {
		t.Fatalf("active: %v, %v", got, err)
	}
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.Status = domain.InstanceStatusPaused
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.AgentHasWork(ctx, "app-lead"); err != nil || got {
		t.Fatalf("paused: %v, %v", got, err)
	}
}
