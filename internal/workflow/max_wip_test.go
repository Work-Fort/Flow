// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func startRule(key, on, when, item string) domain.InstanceRule {
	return domain.InstanceRule{Key: key, On: on, When: when,
		Do: []domain.RuleAction{{Transition: &domain.RuleTransition{Item: item, Transition: "start"}}}}
}

func (f *rulesFixture) setMaxWIP(t *testing.T, instID string, n int) {
	t.Helper()
	inst := wakeInstance(t, f, instID)
	inst.MaxWIP = n
	if err := f.store.UpdateInstance(context.Background(), inst); err != nil {
		t.Fatal(err)
	}
}

func (f *rulesFixture) wantStep(t *testing.T, id, step string) {
	t.Helper()
	if w, err := f.store.GetWorkItem(context.Background(), id); err != nil || w.CurrentStepID != step {
		t.Errorf("%s = %+v, %v; want at %s", id, w, err, step)
	}
}

func TestRules_ItemCreatedSeesWIP(t *testing.T) {
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "say", On: domain.TriggerItemCreated, Do: postAction("NEW {{item.id}} wip={{wip}}")})
	want := func(id, wip string) {
		t.Helper()
		f.newItem(t, "ins_app", id, "")
		if got := f.postsWith("NEW " + id); len(got) != 1 || !strings.Contains(got[0], "wip="+wip) {
			t.Errorf("posts for %s = %v, want wip=%s", id, got, wip)
		}
	}
	want("wi_a", "0")
	want("wi_b", "0") // items at the first step don't count
	f.transition(t, "wi_a", "start")
	want("wi_c", "1")
	f.transition(t, "wi_a", "submit") // a gate counts
	want("wi_d", "1")
	f.finish(t, "wi_b")
	want("wi_e", "1") // a final step doesn't
}

func TestMaxWIP_QueueRunsOneByOne(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil,
		startRule("first", domain.TriggerItemCreated, "wip == 0", "source"),
		startRule("next", domain.TriggerInstanceIdle, "size(ready) > 0", "source"))
	f.setMaxWIP(t, "ins_app", 1)

	f.newItem(t, "ins_app", "wi_a", "")
	f.newItem(t, "ins_app", "wi_b", "")
	f.wantStep(t, "wi_a", "stp_doing")
	f.wantStep(t, "wi_b", "stp_todo")
	_, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_b", TransitionID: "start", ActorAgentID: "agent"})
	if !errors.Is(err, domain.ErrMaxWIP) || !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("start at the limit: %v, want ErrMaxWIP", err)
	}

	f.transition(t, "wi_a", "submit")
	f.wantStep(t, "wi_b", "stp_todo") // wi_a is at the gate
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_a", AgentID: "lead", Comment: "again"}); err != nil {
		t.Fatalf("reject to an active step at the limit: %v", err)
	}
	f.svc.WaitRules()
	f.finish(t, "wi_a")
	f.wantStep(t, "wi_a", "stp_done")
	f.wantStep(t, "wi_b", "stp_doing")
}

// Both rules saw an idle board; the store lets only one start.
func TestMaxWIP_ConcurrentItemCreated(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, startRule("first", domain.TriggerItemCreated, "wip == 0", "source"))
	f.setMaxWIP(t, "ins_app", 1)
	inst := wakeInstance(t, f, "ins_app")
	for _, id := range []string{"wi_a", "wi_b"} {
		if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_app", Title: id, CurrentStepID: "stp_todo"}); err != nil {
			t.Fatal(err)
		}
	}
	var launch []func()
	for _, id := range []string{"wi_a", "wi_b"} {
		w, err := f.store.GetWorkItem(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		run, err := f.svc.fireRules(ctx, inst, ruleEvent{ID: "item.created:" + id, Trigger: domain.TriggerItemCreated, Item: w}, "")
		if err != nil || run == nil {
			t.Fatalf("rule of %s not fired: %v", id, err)
		}
		launch = append(launch, run)
	}
	for _, run := range launch {
		run()
	}
	f.svc.WaitRules()
	steps, failed := map[string]int{}, 0
	for _, w := range f.items(t, "ins_app") {
		steps[w.CurrentStepID]++
		if r := f.run(t, "ins_app", "first", "item.created:"+w.ID); r.Status == domain.RuleRunFailed {
			failed++
			if r.Attempts != 1 || !strings.Contains(r.Error, "max_wip") {
				t.Errorf("losing run = %+v, want one attempt refused by max_wip", r)
			}
		}
	}
	if steps["stp_doing"] != 1 || steps["stp_todo"] != 1 || failed != 1 {
		t.Errorf("steps = %v, failed runs = %d; want one started, one refused", steps, failed)
	}
}

func TestMaxWIP_IdleNeedsRoom(t *testing.T) {
	f := newRulesFixture(t)
	f.addInstance(t, "app", nil, domain.InstanceRule{Key: "low", On: domain.TriggerInstanceIdle, Floor: 3, Do: postAction("LOW wip={{wip}}")})
	f.setMaxWIP(t, "ins_app", 1)
	f.newItem(t, "ins_app", "wi_a", "")
	f.transition(t, "wi_a", "start")
	if got := f.postsWith("LOW"); len(got) != 0 {
		t.Errorf("idle fired at max_wip: %v", got)
	}
	f.finish(t, "wi_a")
	if got := f.postsWith("LOW wip=0"); len(got) != 1 {
		t.Errorf("idle posts = %v, want 1", got)
	}
}

// Auto start leaves items alone at the limit and goes on when an item is done,
// not when it only leaves the worker step.
func TestMaxWIP_AutoStart(t *testing.T) {
	ctx := context.Background()
	f := newAutoStartFixture(t, `{"auto_start":true,"max_parallel":3}`)
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.MaxWIP = 1
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.add(t, "wi_a", nil)
	f.add(t, "wi_b", nil)
	f.started(t, "wi_a")
	f.notStarted(t, "wi_b")
	tmpl, err := f.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		t.Fatal(err)
	}
	move := func(from, to string) {
		t.Helper()
		w, err := f.store.GetWorkItem(ctx, "wi_a")
		if err != nil {
			t.Fatal(err)
		}
		w.CurrentStepID = to
		if err := f.store.UpdateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
		f.svc.emitWakeEvents(ctx, tmpl, inst, w, &domain.TransitionHistory{ID: "th_" + to, WorkItemID: w.ID, FromStepID: from, ToStepID: to})
		f.svc.WaitAutoStart()
	}
	move("stp_df_in_progress", "stp_df_local_review")
	f.notStarted(t, "wi_b")
	move("stp_df_local_review", "stp_df_done")
	f.started(t, "wi_b")
	events, err := f.store.ListAuditEventsByWorkflow(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == domain.AuditEventWorkItemAutoStarted && strings.Contains(string(e.Payload), `"started":false`) {
			t.Errorf("waiting for room was audited as a failed start: %s", e.Payload)
		}
	}
}

// An unblocked item that finds no room is not given up: it starts when an
// active item is done.
func TestMaxWIP_UnblockedWaitsForRoom(t *testing.T) {
	ctx := context.Background()
	f := newUnblockFixture(t, `{"auto_start":"unblocked"}`)
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.MaxWIP = 1
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	f.create(t, &domain.WorkItem{ID: "wi_busy", InstanceID: "ins_wk", CurrentStepID: "stp_df_github_pr_open"})
	f.create(t, &domain.WorkItem{ID: "wi_b1", InstanceID: "ins_other", CurrentStepID: "stp_df_github_pr_open"})
	f.create(t, &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", CurrentStepID: "stp_df_triage"}, "wi_b1")
	step := func() string {
		t.Helper()
		w, err := f.store.GetWorkItem(ctx, "wi_a")
		if err != nil {
			t.Fatal(err)
		}
		return w.CurrentStepID
	}
	f.close(t, "wi_b1")
	if got := step(); got != "stp_df_triage" {
		t.Fatalf("wi_a at %s with no room, want stp_df_triage", got)
	}
	f.close(t, "wi_busy")
	if got := step(); got != "stp_df_in_progress" {
		t.Errorf("wi_a at %s after room was made, want stp_df_in_progress", got)
	}
}

// With a gate as the first step, a decision that would start the item at the
// limit is recorded, and the item stays.
func TestMaxWIP_GateAsFirstStep(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	const tpl = "tpl_gate_first"
	if err := f.store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: tpl, Name: "gate first", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_g_ask", TemplateID: tpl, Key: "ask", Name: "Ask", Type: domain.StepTypeGate, Position: 0,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, RejectionStepID: "stp_g_fix"}},
			{ID: "stp_g_fix", TemplateID: tpl, Key: "fix", Name: "Fix", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_g_work", TemplateID: tpl, Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 2},
			{ID: "stp_g_done", TemplateID: tpl, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "tr_g_go", TemplateID: tpl, Key: "go", Name: "Go", FromStepID: "stp_g_ask", ToStepID: "stp_g_work"},
			{ID: "tr_g_fix", TemplateID: tpl, Key: "fix", Name: "Fix", FromStepID: "stp_g_ask", ToStepID: "stp_g_fix"},
			{ID: "tr_g_fixed", TemplateID: tpl, Key: "fixed", Name: "Fixed", FromStepID: "stp_g_fix", ToStepID: "stp_g_done"},
			{ID: "tr_g_end", TemplateID: tpl, Key: "end", Name: "End", FromStepID: "stp_g_work", ToStepID: "stp_g_done"},
		}}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_g", TemplateID: tpl, TemplateVersion: 1, TeamID: "t", Name: "g", MaxWIP: 1}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"wi_a", "wi_b", "wi_c", "wi_d"} {
		if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_g", Title: id, CurrentStepID: "stp_g_ask"}); err != nil {
			t.Fatal(err)
		}
	}
	approve := func(id, transition string) error {
		_, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: id, AgentID: "lead", TransitionID: transition})
		return err
	}
	if err := approve("wi_a", "tr_g_go"); err != nil {
		t.Fatal(err)
	}
	f.wantStep(t, "wi_a", "stp_g_work")
	_, rejected := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_d", AgentID: "lead", Comment: "no"})
	for id, err := range map[string]error{"wi_b": approve("wi_b", ""), "wi_c": approve("wi_c", "tr_g_go"), "wi_d": rejected} {
		if !errors.Is(err, domain.ErrMaxWIP) || !IsRecordedButBlocked(err) {
			t.Errorf("decision on %s at the limit: %v, want recorded but blocked by ErrMaxWIP", id, err)
		}
		f.wantStep(t, id, "stp_g_ask")
	}
	f.transition(t, "wi_a", "end")
	if err := approve("wi_b", ""); err != nil {
		t.Fatalf("approve again with room: %v", err)
	}
	f.wantStep(t, "wi_b", "stp_g_work")
}
