// SPDX-License-Identifier: Apache-2.0
package workflow_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// planFixture: triage --start--> in_progress (key "in_progress")
// triage --plan--> plan_gate (gate, any 1) --> in_progress
// in_progress --ship--> done, guarded by guard.
type planFixture struct {
	store domain.Store
	svc   *workflow.Service
	inst  string
}

func seedPlan(t *testing.T, guard string) planFixture {
	t.Helper()
	store := openStore(t)
	const id = "tpl_plan"
	tmpl := &domain.WorkflowTemplate{
		ID: id, Name: "Plan", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_p_triage", TemplateID: id, Key: "triage", Name: "Triage", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_p_gate", TemplateID: id, Key: "plan", Name: "Plan", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}},
			{ID: "stp_p_work", TemplateID: id, Key: "in_progress", Name: "In Progress", Type: domain.StepTypeTask, Position: 2},
			{ID: "stp_p_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "trn_p_start", TemplateID: id, Key: "start", Name: "Start", FromStepID: "stp_p_triage", ToStepID: "stp_p_work"},
			{ID: "trn_p_plan", TemplateID: id, Key: "plan", Name: "Plan", FromStepID: "stp_p_triage", ToStepID: "stp_p_gate"},
			{ID: "trn_p_go", TemplateID: id, Key: "go", Name: "Go", FromStepID: "stp_p_gate", ToStepID: "stp_p_work"},
			{ID: "trn_p_ship", TemplateID: id, Key: "ship", Name: "Ship", FromStepID: "stp_p_work", ToStepID: "stp_p_done", Guard: guard},
		},
	}
	inst := seedInstance(t, store, tmpl)
	return planFixture{store: store, svc: workflow.New(store, nil, evaluators.New()), inst: inst}
}

func (f planFixture) item(t *testing.T, step, milestoneID string, bucket domain.Bucket) *domain.WorkItem {
	t.Helper()
	w := &domain.WorkItem{ID: tid("wi"), InstanceID: f.inst, Title: "x", CurrentStepID: step, MilestoneID: milestoneID, Bucket: bucket}
	if err := f.store.CreateWorkItem(context.Background(), w); err != nil {
		t.Fatal(err)
	}
	return w
}

func (f planFixture) transition(id, tr string) error {
	_, err := f.svc.TransitionItem(context.Background(), workflow.TransitionRequest{WorkItemID: id, TransitionID: tr, ActorAgentID: "dev"})
	return err
}

func TestIcebox_StartRefused(t *testing.T) {
	f := seedPlan(t, "")
	ice := f.item(t, "stp_p_triage", "", domain.BucketIcebox)
	err := f.transition(ice.ID, "trn_p_start")
	if !errors.Is(err, domain.ErrGuardDenied) {
		t.Fatalf("start iceboxed item: err = %v, want ErrGuardDenied", err)
	}
	// Other steps are fine, and so is starting below the cutline.
	if err := f.transition(ice.ID, "trn_p_plan"); err != nil {
		t.Fatalf("plan iceboxed item: %v", err)
	}
	backlog := f.item(t, "stp_p_triage", "", "")
	if err := f.transition(backlog.ID, "trn_p_start"); err != nil {
		t.Fatalf("start unassigned item: %v", err)
	}

	// The approval auto-advance path refuses too.
	_, err = f.svc.ApproveItem(context.Background(), workflow.ApproveRequest{WorkItemID: ice.ID, AgentID: "lead"})
	if !errors.Is(err, domain.ErrGuardDenied) {
		t.Fatalf("approve into in_progress: err = %v, want ErrGuardDenied", err)
	}
	backlogKey := domain.BucketBacklog
	if _, err := f.store.PlaceWorkItem(context.Background(), ice.ID, &domain.WorkItemPlacement{Bucket: &backlogKey}); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.ApproveItem(context.Background(), workflow.ApproveRequest{WorkItemID: ice.ID, AgentID: "lead"})
	if err != nil || got.CurrentStepID != "stp_p_work" {
		t.Fatalf("approve after un-icebox = %+v, %v", got, err)
	}
}

func TestGuard_PlanningFields(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		guard string
		allow map[string]bool // item name -> allowed
	}{
		{`item.milestone_status == "active"`, map[string]bool{"first": true, "second": true, "planned": false, "none": false}},
		{`item.milestone_position == 1`, map[string]bool{"first": true, "second": false, "planned": true, "none": false}},
		{`item.milestone_key == "m2"`, map[string]bool{"first": false, "second": true, "planned": false, "none": false}},
		{`item.bucket == "backlog" && item.rank > 0`, map[string]bool{"first": true, "second": true, "planned": true, "none": true}},
		{`item.milestone_id == ""`, map[string]bool{"first": false, "second": false, "planned": false, "none": true}},
	} {
		t.Run(tc.guard, func(t *testing.T) {
			f := seedPlan(t, tc.guard)
			ms := map[string]*domain.Milestone{}
			for _, k := range []string{"m1", "m2", "m3"} {
				status := domain.MilestoneStatusActive
				if k == "m3" {
					status = domain.MilestoneStatusPlanned
				}
				m := &domain.Milestone{Key: k, Name: k, ScopeType: domain.MilestoneScopeTeam, ScopeID: "team-test", Status: status}
				if err := f.svc.CreateMilestone(ctx, m, "lead"); err != nil {
					t.Fatal(err)
				}
				ms[k] = m
			}
			items := map[string]*domain.WorkItem{
				"first":   f.item(t, "stp_p_work", ms["m1"].ID, ""),
				"second":  f.item(t, "stp_p_work", ms["m2"].ID, ""),
				"planned": f.item(t, "stp_p_work", ms["m3"].ID, ""),
				"none":    f.item(t, "stp_p_work", "", ""),
			}
			for name, w := range items {
				err := f.transition(w.ID, "trn_p_ship")
				if tc.allow[name] && err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if !tc.allow[name] && !errors.Is(err, domain.ErrGuardDenied) {
					t.Errorf("%s: err = %v, want ErrGuardDenied", name, err)
				}
			}
		})
	}
}

func TestMilestoneService_Audit(t *testing.T) {
	ctx := context.Background()
	f := seedPlan(t, "")
	a := &domain.Milestone{Key: "a", Name: "A", ScopeType: domain.MilestoneScopeOrg, Status: domain.MilestoneStatusActive}
	b := &domain.Milestone{Key: "b", Name: "B", ScopeType: domain.MilestoneScopeOrg}
	for _, m := range []*domain.Milestone{a, b} {
		if err := f.svc.CreateMilestone(ctx, m, "lead"); err != nil {
			t.Fatal(err)
		}
	}
	f.item(t, "stp_p_triage", a.ID, "")
	res, err := f.svc.CompleteMilestone(ctx, a.ID, domain.CompleteMilestoneRequest{}, "lead")
	if err != nil {
		t.Fatal(err)
	}
	if res.CarryOverMilestoneID != b.ID || res.PromotedMilestoneID != b.ID || res.CarriedItems != 1 {
		t.Fatalf("completion = %+v", res)
	}
	events, err := f.store.ListAuditEventsByAgent(ctx, "lead")
	if err != nil {
		t.Fatal(err)
	}
	var types []domain.AuditEventType
	for _, e := range events {
		types = append(types, e.Type)
	}
	want := []domain.AuditEventType{domain.AuditEventMilestoneCreated, domain.AuditEventMilestoneCreated, domain.AuditEventMilestoneCompleted}
	if len(types) != len(want) {
		t.Fatalf("audit types = %v, want %v", types, want)
	}
	for i := range want {
		if types[i] != want[i] {
			t.Fatalf("audit types = %v, want %v", types, want)
		}
	}
	if s := string(events[2].Payload); !contains(s, `"carried_items":1`) || !contains(s, `"promoted_milestone_id":"`+b.ID+`"`) {
		t.Errorf("completion payload = %s", s)
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
