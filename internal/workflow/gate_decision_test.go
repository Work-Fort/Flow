// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func gateDecisions(t *testing.T, svc *Service, itemID, caller string) GateDecisions {
	t.Helper()
	d, err := svc.GateDecisions(context.Background(), itemID,
		ApproveRequest{WorkItemID: itemID, CallerID: caller, AuthMethod: "key"},
		RejectRequest{WorkItemID: itemID, CallerID: caller, AuthMethod: "key"})
	if err != nil {
		t.Fatalf("%s on %s: %v", caller, itemID, err)
	}
	return d
}

func TestGateDecisions_Guards(t *testing.T) {
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	if d := gateDecisions(t, f.svc, w.ID, "show-lead"); d != (GateDecisions{}) {
		t.Errorf("denied agent = %+v", d)
	}
	if d := gateDecisions(t, f.svc, w.ID, "kaz"); d != (GateDecisions{CanApprove: true, CanReject: true}) {
		t.Errorf("kaz = %+v", d)
	}
	if a := f.approvals(t, w.ID); len(a) != 0 || f.stepOf(t, w.ID) != "stp_review" {
		t.Errorf("asking changed the item: %+v", a)
	}
	// Not at a gate any more.
	if _, err := f.svc.ApproveItem(context.Background(), ApproveRequest{WorkItemID: w.ID, CallerID: "kaz"}); err != nil {
		t.Fatal(err)
	}
	if d := gateDecisions(t, f.svc, w.ID, "kaz"); d != (GateDecisions{}) {
		t.Errorf("after the gate = %+v", d)
	}
}

// updateGate changes the review gate of the fixture's template.
func (f *gateCardFixture) updateGate(t *testing.T, change func(*domain.ApprovalConfig, []domain.Transition)) {
	t.Helper()
	ctx := context.Background()
	tmpl, err := f.store.GetTemplate(ctx, showTemplate)
	if err != nil {
		t.Fatal(err)
	}
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == "stp_review" {
			change(tmpl.Steps[i].Approval, tmpl.Transitions)
		}
	}
	if err := f.store.UpdateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
}

// The requester of a no_self_approval gate may reject but not approve.
func TestGateDecisions_Requester(t *testing.T) {
	f := newGateCardFixture(t)
	f.updateGate(t, func(a *domain.ApprovalConfig, _ []domain.Transition) { a.NoSelfApproval = true })
	w := f.item(t, "wi_1", `{"requester":"kaz"}`)
	if d := gateDecisions(t, f.svc, w.ID, "Kaz"); d != (GateDecisions{CanReject: true}) {
		t.Errorf("requester = %+v", d)
	}
}

// A guard that cannot be evaluated for the item refuses the decision, so the
// answer is false, not an error.
func TestGateDecisions_GuardNeedsMissingField(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	f.updateGate(t, func(_ *domain.ApprovalConfig, trs []domain.Transition) {
		for i := range trs {
			if trs[i].ID == "tr_rework" {
				trs[i].Guard = `item.fields.reviewed == true`
			}
		}
	})
	w := f.item(t, "wi_1", "")
	if d := gateDecisions(t, f.svc, w.ID, "kaz"); d != (GateDecisions{CanApprove: true}) {
		t.Errorf("decisions = %+v", d)
	}
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w.ID, CallerID: "kaz"}); !errors.Is(err, domain.ErrInvalidGuard) {
		t.Errorf("reject = %v", err)
	}
}

// An agent Hive does not know holds no role; without an answer from Hive the
// decision is unknown.
func TestGateDecisions_Hive(t *testing.T) {
	s := openHumanStore(t)
	w := gateFixture(t, s, "", false)
	hive := &roleIdentity{roles: map[string][]string{"agent-r": {"reviewers"}}, err: domain.ErrNotFound}
	svc := New(s, hive, evaluators.New())
	if d := gateDecisions(t, svc, w.ID, "agent-r"); d != (GateDecisions{CanApprove: true, CanReject: true}) {
		t.Errorf("reviewer = %+v", d)
	}
	if d := gateDecisions(t, svc, w.ID, "agent-x"); d != (GateDecisions{}) {
		t.Errorf("unknown agent = %+v", d)
	}
	hive.err = errors.New("hive: down")
	if _, err := svc.GateDecisions(context.Background(), w.ID, ApproveRequest{CallerID: "agent-x"}, RejectRequest{CallerID: "agent-x"}); !errors.Is(err, hive.err) {
		t.Errorf("hive down = %v", err)
	}
}

// A gate that rejects to a step of another template never moves an item there,
// and the refused rejection is not recorded.
func TestReject_StepOfAnotherTemplate(t *testing.T) {
	f := newGateCardFixture(t)
	if err := SeedBuiltinTemplates(context.Background(), f.store); err != nil {
		t.Fatal(err)
	}
	f.updateGate(t, func(a *domain.ApprovalConfig, _ []domain.Transition) { a.RejectionStepID = "stp_df_in_progress" })
	w := f.item(t, "wi_1", "")
	_, err := f.svc.RejectItem(context.Background(), RejectRequest{WorkItemID: w.ID, CallerID: "kaz"})
	if !errors.Is(err, domain.ErrForeignStep) || !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("reject = %v", err)
	}
	if a := f.approvals(t, w.ID); len(a) != 0 || f.stepOf(t, w.ID) != "stp_review" {
		t.Errorf("the refused rejection changed the item: step %s, approvals %+v", f.stepOf(t, w.ID), a)
	}
	if d := gateDecisions(t, f.svc, w.ID, "kaz"); d != (GateDecisions{CanApprove: true}) {
		t.Errorf("decisions = %+v", d)
	}
}
