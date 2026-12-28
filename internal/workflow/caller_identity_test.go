// SPDX-License-Identifier: Apache-2.0
package workflow_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestTransitionItem_GuardsSeeTheCaller checks whom guards and the history see
// as the actor of a transition.
func TestTransitionItem_GuardsSeeTheCaller(t *testing.T) {
	const (
		byName = `actor.agent_id in ["lead", "system:nexus"]`
		byRole = `actor.role_id == "publisher"`
	)
	hive := &stubIdentity{roles: map[string][]string{"lead": {"publisher"}, "dev": {"developer"}}}
	hiveDown := &stubIdentity{err: errors.New("connection refused")}
	dev, lead := []string{"dev", "usr-dev"}, []string{"lead", "usr-lead"}
	for _, tc := range []struct {
		name, guard, requiredRole string
		identity                  domain.IdentityProvider
		req                       workflow.TransitionRequest
		wantErr                   error // nil: the transition is made
		anyErr                    bool
		by, onBehalfOf            string
	}{
		{name: "another name", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "lead", CallerIDs: dev}, wantErr: domain.ErrGuardDenied},
		{name: "an internal actor's name", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "system:nexus", CallerIDs: dev}, wantErr: domain.ErrGuardDenied},
		{name: "own name", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "lead", CallerIDs: lead}, by: "lead"},
		{name: "no name", guard: byName, req: workflow.TransitionRequest{CallerIDs: lead}, by: "lead"},
		{name: "for someone else", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "dev", CallerIDs: lead}, by: "lead", onBehalfOf: "dev"},
		{name: "no caller", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "lead"}, by: "lead"},
		{name: "internal actor", guard: byName, req: workflow.TransitionRequest{ActorAgentID: "system:nexus"}, by: "system:nexus"},
		{name: "name guard without Hive", guard: byName, identity: hiveDown, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: lead}, by: "lead"},

		{name: "role not held", guard: byRole, identity: hive, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: dev}, wantErr: domain.ErrGuardDenied},
		{name: "role of another name", guard: byRole, identity: hive, req: workflow.TransitionRequest{ActorAgentID: "lead", ActorRoleID: "publisher", CallerIDs: dev}, wantErr: domain.ErrGuardDenied},
		{name: "role held", guard: byRole, identity: hive, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: lead}, by: "lead"},
		{name: "role held as a group", guard: byRole, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: dev, CallerGroups: []string{"publisher"}}, by: "dev"},
		{name: "role that cannot be checked", guard: byRole, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: lead}, wantErr: domain.ErrGuardDenied},
		{name: "role while Hive is down", guard: byRole, identity: hiveDown, req: workflow.TransitionRequest{ActorRoleID: "publisher", CallerIDs: lead}, anyErr: true},
		{name: "role without caller", guard: byRole, req: workflow.TransitionRequest{ActorAgentID: "x", ActorRoleID: "publisher"}, by: "x"},

		{name: "required role of another name", requiredRole: "publisher", identity: hive, req: workflow.TransitionRequest{ActorAgentID: "lead", CallerIDs: dev}, wantErr: domain.ErrPermissionDenied},
		{name: "required role held", requiredRole: "publisher", identity: hive, req: workflow.TransitionRequest{ActorAgentID: "dev", CallerIDs: lead}, by: "lead", onBehalfOf: "dev"},
		{name: "required role as a group", requiredRole: "publisher", identity: hive, req: workflow.TransitionRequest{CallerIDs: dev, CallerGroups: []string{"publisher"}}, by: "dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, store := context.Background(), newTestStore(t)
			tpl, a, b, tr := tid("tpl"), tid("stp"), tid("stp"), tid("tr")
			if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{
				ID: tpl, Name: "Guarded", Version: 1,
				Steps: []domain.Step{
					{ID: a, TemplateID: tpl, Key: "a", Name: "A", Type: domain.StepTypeTask},
					{ID: b, TemplateID: tpl, Key: "b", Name: "B", Type: domain.StepTypeTask, Position: 1},
				},
				Transitions: []domain.Transition{{ID: tr, TemplateID: tpl, Key: "go", Name: "Go", FromStepID: a, ToStepID: b,
					Guard: tc.guard, RequiredRoleID: tc.requiredRole}},
			}); err != nil {
				t.Fatal(err)
			}
			item := buildWorkItem(t, store, buildInstance(t, store, tpl).ID, a)
			req := tc.req
			req.WorkItemID, req.TransitionID = item.ID, tr
			_, err := workflow.New(store, tc.identity, evaluators.New()).TransitionItem(ctx, req)
			hist, herr := store.GetTransitionHistory(ctx, item.ID)
			if herr != nil {
				t.Fatal(herr)
			}
			if tc.wantErr != nil || tc.anyErr {
				if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) || len(hist) != 0 {
					t.Fatalf("err = %v, want %v; history %+v", err, tc.wantErr, hist)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(hist) != 1 || hist[0].TriggeredBy != tc.by || hist[0].OnBehalfOf != tc.onBehalfOf {
				t.Fatalf("history = %+v, want by %q on behalf of %q", hist[0], tc.by, tc.onBehalfOf)
			}
		})
	}
}

// TestGateDecision_GoesByTheCaller checks that the approver role is that of the
// caller, and that approvals, history and audit record the caller.
func TestGateDecision_GoesByTheCaller(t *testing.T) {
	ctx := context.Background()
	hive := &stubIdentity{roles: map[string][]string{"lead": {"role-pm"}}}
	for _, approve := range []bool{true, false} {
		store := newTestStore(t)
		svc := workflow.New(store, hive, evaluators.New())
		f := buildGateTemplateWithApproverRole(t, store, "role-pm")
		inst := buildInstance(t, store, f.tmpl.ID)
		item := buildWorkItem(t, store, inst.ID, gateStepID(f))
		if _, err := store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{
			FieldsPatch: map[string]json.RawMessage{"access_request": json.RawMessage("true")},
		}); err != nil {
			t.Fatal(err)
		}
		decide := func(caller, named string) error {
			var err error
			if approve {
				_, err = svc.ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: item.ID, AgentID: named, CallerID: caller})
			} else {
				_, err = svc.RejectItem(ctx, workflow.RejectRequest{WorkItemID: item.ID, AgentID: named, CallerID: caller})
			}
			return err
		}
		if err := decide("dev", "lead"); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Fatalf("approve=%v naming another approver: err = %v", approve, err)
		}
		if err := decide("lead", "kaz"); err != nil {
			t.Fatal(err)
		}
		got, err := store.ListApprovals(ctx, item.ID, "")
		if err != nil || len(got) != 1 || got[0].AgentID != "lead" || got[0].OnBehalfOf != "kaz" {
			t.Fatalf("approve=%v: approvals = %+v, %v", approve, got, err)
		}
		typ := domain.AuditEventAccessRequestApproved
		if !approve {
			typ = domain.AuditEventAccessRequestRejected
		}
		evs, err := store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: inst.ID, EventType: string(typ)})
		if err != nil || len(evs) != 1 || evs[0].AgentID != "lead" {
			t.Fatalf("audit = %+v, %v", evs, err)
		}
		var p map[string]any
		if err := json.Unmarshal(evs[0].Payload, &p); err != nil || p["approver"] != "lead" || p["on_behalf_of"] != "kaz" {
			t.Fatalf("audit payload = %s, %v", evs[0].Payload, err)
		}
		if approve {
			hist, err := store.GetTransitionHistory(ctx, item.ID)
			if err != nil || len(hist) != 1 || hist[0].TriggeredBy != "lead" || hist[0].OnBehalfOf != "kaz" {
				t.Fatalf("history = %+v, %v", hist, err)
			}
		}
	}
}
