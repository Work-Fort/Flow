// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func newHoldTest(t *testing.T) (*HoldControl, domain.Store) {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	pol, err := policy.Parse([]byte(`{
		"flow": [
			{"project": "*", "principals": ["alice", "adjutant", "agent-x", "mallory-svc"], "capabilities": ["agent_control:hold", "agent_control:release", "agent_control:read"]},
			{"project": "*", "principals": ["adjutant"], "capabilities": ["agent_control:delegate"]},
			{"project": "*", "principals": ["bob"], "capabilities": ["agent_control:read"]},
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(store, fixedPolicy{pol})
	names := newReservedNames([]string{"adjutant", "mallory-svc"})
	return NewHoldControl(workflow.New(store, nil), authz, names), store
}

func as(username string, mod ...func(*flowauth.Identity)) context.Context {
	id := flowauth.Identity{Subject: username, Username: username, AuthMethod: "oidc"}
	for _, m := range mod {
		m(&id)
	}
	return flowauth.ContextWithIdentity(context.Background(), id)
}

func asAgent(id *flowauth.Identity) { id.Agent = true }
func viaKey(id *flowauth.Identity)  { id.AuthMethod = "key" }

func TestHolds_CreateIdempotentAndGenerations(t *testing.T) {
	hc, store := newHoldTest(t)
	ctx := as("alice")
	req := &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_073f0387", Reason: "check it"}
	h, created, err := hc.Create(ctx, req)
	if err != nil || !created || h.GetGeneration() != 1 || h.GetState() != domain.HoldAccepted || h.GetActor().GetUsername() != "alice" {
		t.Fatalf("Create = %v, %v, %v", h, created, err)
	}
	again, created, err := hc.Create(ctx, req)
	if err != nil || created || again.GetHoldId() != h.GetHoldId() {
		t.Fatalf("second Create = %v, %v, %v; want the open hold", again, created, err)
	}
	act, err := hc.Active(as("bob"), "worker:wkr_wi_073f0387")
	if err != nil || !act.GetActive() || act.GetHold().GetHoldId() != h.GetHoldId() {
		t.Fatalf("Active = %v, %v", act, err)
	}

	// A stale generation is a conflict; the right one releases.
	_, err = hc.Release(ctx, h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 7})
	if c := holdConflictProto(err); c == nil || c.GetCode() != "stale_generation" {
		t.Fatalf("Release with stale generation = %v", err)
	}
	rel, err := hc.Release(ctx, h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1})
	if err != nil || rel.GetState() != domain.HoldReleased || rel.GetReleasedBy().GetUsername() != "alice" || rel.GetReleasedAt() == nil {
		t.Fatalf("Release = %v, %v", rel, err)
	}
	_, err = hc.Release(ctx, h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1})
	if c := holdConflictProto(err); c == nil || c.GetCode() != "already_released" {
		t.Fatalf("second Release = %v", err)
	}
	if act, err := hc.Active(ctx, "worker:wkr_wi_073f0387"); err != nil || act.Active == nil || act.GetActive() {
		t.Fatalf("Active after release = %v, %v; want active=false", act, err)
	}
	h2, created, err := hc.Create(ctx, req)
	if err != nil || !created || h2.GetGeneration() != 2 {
		t.Fatalf("Create after release = %v, %v, %v; want generation 2", h2, created, err)
	}

	// Every change is audited.
	events, err := store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	n := map[domain.AuditEventType]int{}
	for _, e := range events {
		n[e.Type]++
	}
	if n[domain.AuditEventHoldCreated] != 2 || n[domain.AuditEventHoldReleased] != 1 {
		t.Errorf("audit events = %v, want 2 created and 1 released", n)
	}
}

func TestHolds_PeopleOnly(t *testing.T) {
	hc, _ := newHoldTest(t)
	req := &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-x"}
	for name, ctx := range map[string]context.Context{
		"agent token":               as("agent-x", asAgent),
		"target's own key":          as("agent-x", viaKey),
		"service key":               as("mallory-svc", viaKey),
		"mtls service":              as("mallory-svc", func(id *flowauth.Identity) { id.AuthMethod = "mtls" }),
		"bot":                       as("bot_flow", viaKey),
		"person without permission": as("bob"),
		"anonymous":                 context.Background(),
	} {
		if _, _, err := hc.Create(ctx, req); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: Create = %v, want permission denied", name, err)
		}
	}
	// A person may not name someone else as the actor.
	named := &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-y", Actor: &commonv1.ActorRef{Username: "carol"}}
	if _, _, err := hc.Create(as("alice"), named); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("person naming another actor: %v", err)
	}
	// A person holding a key under their own name is still a person.
	if _, _, err := hc.Create(as("alice", viaKey), &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-y"}); err != nil {
		t.Errorf("person with a key: %v", err)
	}
	// Agents may not release either.
	h, _, err := hc.Create(as("alice"), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hc.Release(as("agent-x", asAgent), h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("agent Release = %v, want permission denied", err)
	}
}

func TestHolds_Delegate(t *testing.T) {
	hc, _ := newHoldTest(t)
	svc := as("adjutant", viaKey)
	// A delegate must name a person.
	if _, _, err := hc.Create(svc, &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-x"}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("delegate without actor = %v", err)
	}
	// The actor's own permission is checked.
	if _, _, err := hc.Create(svc, &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-x", Actor: &commonv1.ActorRef{Username: "bob", Kind: "user"}}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("delegate for bob = %v, want permission denied", err)
	}
	// An agent or service is never the actor.
	if _, _, err := hc.Create(svc, &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-y", Actor: &commonv1.ActorRef{Username: "mallory-svc"}}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("delegate for a service = %v, want permission denied", err)
	}
	// Without agent_control:delegate a service cannot name anyone.
	if _, _, err := hc.Create(as("mallory-svc", viaKey), &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-x", Actor: &commonv1.ActorRef{Username: "alice"}}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("service without delegate = %v, want permission denied", err)
	}
	h, created, err := hc.Create(svc, &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-x", Actor: &commonv1.ActorRef{Username: "alice", Kind: "user"}})
	if err != nil || !created {
		t.Fatalf("delegate for alice = %v, %v", h, err)
	}
	if h.GetActor().GetUsername() != "alice" || h.GetActor().GetKind() != "user" || h.GetDelegate().GetUsername() != "adjutant" || h.GetDelegate().GetKind() != "service" {
		t.Errorf("recorded actor %v, delegate %v", h.GetActor(), h.GetDelegate())
	}
	rel, err := hc.Release(svc, h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1, Actor: &commonv1.ActorRef{Username: "alice"}})
	if err != nil || rel.GetReleasedBy().GetUsername() != "alice" || rel.GetReleasedDelegate().GetUsername() != "adjutant" {
		t.Fatalf("delegated Release = %v, %v", rel, err)
	}
}

func TestHolds_TargetValidation(t *testing.T) {
	hc, _ := newHoldTest(t)
	for _, target := range []string{"worker:wi_1", "vm:x", "agent:", "nokind"} {
		if _, err := hc.Active(as("alice"), target); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("Active(%q) = %v, want validation error", target, err)
		}
	}
	if got := domain.WorkerHoldTarget("wi_073f0387"); got != "worker:wkr_wi_073f0387" {
		t.Errorf("WorkerHoldTarget = %q", got)
	}
}
