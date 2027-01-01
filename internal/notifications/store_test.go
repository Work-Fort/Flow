// SPDX-License-Identifier: Apache-2.0
package notifications_test

import (
	"context"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/notifications"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// env is a wrapped SQLite store with a review template (work -> gate with
// approver role reviewers -> done; the gate rejects back to work), a
// template whose gate targets nobody, and an instance of each in prj_1.
type env struct {
	t     *testing.T
	ctx   context.Context
	store *notifications.Store
	sub   *notifications.Subscription
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	base, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = base.Close() })
	for _, tpl := range []*domain.WorkflowTemplate{{
		ID: "tpl_rev", Name: "review", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_work", TemplateID: "tpl_rev", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_gate", TemplateID: "tpl_rev", Key: "gate", Name: "Review", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeUnanimous, RequiredApprovers: 2, ApproverRoleID: "reviewers", RejectionStepID: "stp_work"}},
			{ID: "stp_done", TemplateID: "tpl_rev", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_submit", TemplateID: "tpl_rev", Key: "submit", FromStepID: "stp_work", ToStepID: "stp_gate"},
			{ID: "trn_pass", TemplateID: "tpl_rev", Key: "pass", FromStepID: "stp_gate", ToStepID: "stp_done"},
			{ID: "trn_back", TemplateID: "tpl_rev", Key: "back", FromStepID: "stp_gate", ToStepID: "stp_work"},
		},
	}, {
		ID: "tpl_pub", Name: "publish", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_pwork", TemplateID: "tpl_pub", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_pgate", TemplateID: "tpl_pub", Key: "gate", Name: "Publish", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}},
			{ID: "stp_pdone", TemplateID: "tpl_pub", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_psubmit", TemplateID: "tpl_pub", Key: "submit", FromStepID: "stp_pwork", ToStepID: "stp_pgate"},
			{ID: "trn_ppass", TemplateID: "tpl_pub", Key: "pass", FromStepID: "stp_pgate", ToStepID: "stp_pdone"},
		},
	}} {
		if err := base.CreateTemplate(ctx, tpl); err != nil {
			t.Fatal(err)
		}
	}
	if err := base.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_test", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := base.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "alpha", ChannelName: "#alpha", VocabularyID: "voc_test"}); err != nil {
		t.Fatal(err)
	}
	for _, inst := range []*domain.WorkflowInstance{
		{ID: "ins_rev", TemplateID: "tpl_rev", ProjectID: "prj_1", Name: "rev"},
		{ID: "ins_pub", TemplateID: "tpl_pub", ProjectID: "prj_1", Name: "pub"},
	} {
		inst.TemplateVersion, inst.TeamID, inst.Status = 1, "tm_1", domain.InstanceStatusActive
		if err := base.CreateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	s := notifications.WrapStore(base)
	sub := s.Hub().Subscribe()
	t.Cleanup(sub.Close)
	return &env{t: t, ctx: ctx, store: s, sub: sub}
}

// published returns the rows published since the last call.
func (e *env) published() []*domain.Notification {
	e.t.Helper()
	var out []*domain.Notification
	for {
		select {
		case n := <-e.sub.Events():
			out = append(out, n)
		default:
			return out
		}
	}
}

func (e *env) create(w *domain.WorkItem) *domain.WorkItem {
	e.t.Helper()
	if w.Priority == "" {
		w.Priority = domain.PriorityNormal
	}
	if err := e.store.CreateWorkItem(e.ctx, w); err != nil {
		e.t.Fatal(err)
	}
	return w
}

func (e *env) update(id string, f func(w *domain.WorkItem)) {
	e.t.Helper()
	w, err := e.store.GetWorkItem(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	f(w)
	if err := e.store.UpdateWorkItem(e.ctx, w); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) active(id string) []*domain.Notification {
	e.t.Helper()
	rows, err := e.store.ListNotifications(e.ctx, domain.NotificationQuery{WorkItemID: id, ActiveOnly: true})
	if err != nil {
		e.t.Fatal(err)
	}
	return rows
}

func expectNotification(t *testing.T, n *domain.Notification, recipient, role, action string) {
	t.Helper()
	if n.Kind != domain.NotificationKindNotification || n.RecipientPrincipal != recipient || n.TargetRole != role || n.Action != action {
		t.Fatalf("want notification to %q/%q (%s), got %+v", recipient, role, action, n)
	}
}

func expectDismiss(t *testing.T, n *domain.Notification, recipient string, upTo int64) {
	t.Helper()
	if n.Kind != domain.NotificationKindDismiss || n.RecipientPrincipal != recipient || n.UpToID != upTo || n.Channel != n.WorkItemID {
		t.Fatalf("want dismiss for %q up to %d, got %+v", recipient, upTo, n)
	}
}

func TestAssignReassignAndComplete(t *testing.T) {
	e := newEnv(t)
	e.create(&domain.WorkItem{ID: "wi_1", InstanceID: "ins_rev", Title: "Write it", CurrentStepID: "stp_work", AssignedAgentID: "ann"})
	got := e.published()
	if len(got) != 1 {
		t.Fatalf("published = %v", got)
	}
	n := got[0]
	expectNotification(t, n, "ann", "", domain.NotificationActionAssigned)
	if n.ID <= 0 || n.Channel != "wi_1" || n.WorkItemID != "wi_1" || n.ProjectID != "prj_1" || n.InstanceID != "ins_rev" ||
		n.Title != "Write it" || n.Urgency != "active" || n.Route != "/flow/work-items/wi_1?project_id=prj_1" ||
		n.StepID != "stp_work" || n.SentAt.IsZero() || n.Body != "Assigned to you · Work" {
		t.Fatalf("notification = %+v", n)
	}

	// Other updates notify nobody.
	e.update("wi_1", func(w *domain.WorkItem) { w.Title = "Write it well"; w.AssignedAgentID = "ANN" })
	if got := e.published(); len(got) != 0 {
		t.Fatalf("title change published %v", got)
	}

	// Reassigning dismisses ann's notification for ann and notifies bob.
	e.update("wi_1", func(w *domain.WorkItem) { w.AssignedAgentID = "bob" })
	got = e.published()
	if len(got) != 2 {
		t.Fatalf("reassign published %v", got)
	}
	expectDismiss(t, got[0], "ANN", n.ID)
	expectNotification(t, got[1], "bob", "", domain.NotificationActionAssigned)
	if a := e.active("wi_1"); len(a) != 1 || a[0].ID != got[1].ID {
		t.Fatalf("active = %v", a)
	}

	// Unassigning dismisses bob's.
	e.update("wi_1", func(w *domain.WorkItem) { w.AssignedAgentID = "" })
	got = e.published()
	if len(got) != 1 {
		t.Fatalf("unassign published %v", got)
	}
	expectDismiss(t, got[0], "bob", got[0].UpToID)

	// Assigned again, then moved to a terminal step: everything dismissed,
	// nothing new.
	e.update("wi_1", func(w *domain.WorkItem) { w.AssignedAgentID = "cy" })
	cy := e.published()[0]
	e.update("wi_1", func(w *domain.WorkItem) { w.CurrentStepID = "stp_done" })
	got = e.published()
	if len(got) != 1 {
		t.Fatalf("complete published %v", got)
	}
	expectDismiss(t, got[0], "", cy.ID)
	if a := e.active("wi_1"); len(a) != 0 {
		t.Fatalf("active after complete = %v", a)
	}
}

func TestCreateAtTerminalOrUntargetedStepNotifiesNobody(t *testing.T) {
	e := newEnv(t)
	e.create(&domain.WorkItem{ID: "wi_done", InstanceID: "ins_rev", Title: "Done", CurrentStepID: "stp_done", AssignedAgentID: "ann"})
	e.create(&domain.WorkItem{ID: "wi_free", InstanceID: "ins_rev", Title: "Free", CurrentStepID: "stp_work"})
	e.create(&domain.WorkItem{ID: "wi_pub", InstanceID: "ins_pub", Title: "Publish", CurrentStepID: "stp_pgate"})
	if got := e.published(); len(got) != 0 {
		t.Fatalf("published %v", got)
	}
}

// reviewers is a directory in which everyone has the gate's approver role.
type reviewers struct{ domain.IdentityProvider }

func (reviewers) GetAgentRoles(context.Context, string) ([]domain.IdentityRole, error) {
	return []domain.IdentityRole{{ID: "reviewers"}}, nil
}

func TestGateLifecycleThroughWorkflow(t *testing.T) {
	e := newEnv(t)
	svc := workflow.New(e.store, reviewers{}, evaluators.New())
	e.create(&domain.WorkItem{ID: "wi_g", InstanceID: "ins_rev", Title: "Review me", CurrentStepID: "stp_work", AssignedAgentID: "dev"})
	devN := e.published()[0]

	if _, err := svc.TransitionItem(e.ctx, workflow.TransitionRequest{WorkItemID: "wi_g", TransitionID: "trn_submit", ActorAgentID: "dev"}); err != nil {
		t.Fatal(err)
	}
	got := e.published()
	if len(got) != 3 {
		t.Fatalf("submit published %v", got)
	}
	expectDismiss(t, got[0], "", devN.ID)
	expectNotification(t, got[1], "dev", "", domain.NotificationActionAssigned)
	expectNotification(t, got[2], "", "reviewers", domain.NotificationActionApproval)
	role := got[2]
	if role.StepID != "stp_gate" || role.Body != "Waiting for your approval · Review" {
		t.Fatalf("role notification = %+v", role)
	}

	// One of two approvals: the gate stays open; the approver's clients drop it.
	if _, err := svc.ApproveItem(e.ctx, workflow.ApproveRequest{WorkItemID: "wi_g", AgentID: "ann"}); err != nil {
		t.Fatal(err)
	}
	got = e.published()
	if len(got) != 1 {
		t.Fatalf("approve published %v", got)
	}
	expectDismiss(t, got[0], "ann", role.ID)
	if a := e.active("wi_g"); len(a) != 2 {
		t.Fatalf("role notification must stay active for other reviewers: %v", a)
	}

	// A rejection sends the item back to work: approver dismiss, then the
	// gate's notifications go and the assignee is notified again.
	if _, err := svc.RejectItem(e.ctx, workflow.RejectRequest{WorkItemID: "wi_g", AgentID: "bob"}); err != nil {
		t.Fatal(err)
	}
	got = e.published()
	if len(got) != 3 {
		t.Fatalf("reject published %v", got)
	}
	expectDismiss(t, got[0], "bob", role.ID)
	expectDismiss(t, got[1], "", role.ID)
	expectNotification(t, got[2], "dev", "", domain.NotificationActionAssigned)
	if got[2].StepID != "stp_work" {
		t.Fatalf("rework notification = %+v", got[2])
	}
}

func TestPatchReassigns(t *testing.T) {
	e := newEnv(t)
	e.create(&domain.WorkItem{ID: "wi_p", InstanceID: "ins_rev", Title: "Patch", CurrentStepID: "stp_work"})
	who := "ann"
	if _, err := e.store.PatchWorkItem(e.ctx, "wi_p", &domain.WorkItemPatch{AssignedAgentID: &who}); err != nil {
		t.Fatal(err)
	}
	got := e.published()
	if len(got) != 1 {
		t.Fatalf("patch published %v", got)
	}
	expectNotification(t, got[0], "ann", "", domain.NotificationActionAssigned)
	title := "Renamed"
	if _, err := e.store.PatchWorkItem(e.ctx, "wi_p", &domain.WorkItemPatch{Title: &title}); err != nil {
		t.Fatal(err)
	}
	if got := e.published(); len(got) != 0 {
		t.Fatalf("title patch published %v", got)
	}
}

func TestHub(t *testing.T) {
	h := notifications.NewHub()
	slow := h.Subscribe()
	fast := h.Subscribe()
	defer fast.Close()
	for i := range 300 {
		h.Publish(&domain.Notification{ID: int64(i + 1)})
		if i < 200 {
			<-fast.Events()
		}
	}
	select {
	case <-slow.Lost():
	case <-time.After(time.Second):
		t.Fatal("slow subscriber not dropped")
	}
	select {
	case <-fast.Lost():
		t.Fatal("fast subscriber dropped")
	default:
	}
	slow.Close()
	h.Close()
	h.Close()
	<-fast.Lost()
	<-h.Done()
	late := h.Subscribe()
	<-late.Lost()
	late.Close()
}
