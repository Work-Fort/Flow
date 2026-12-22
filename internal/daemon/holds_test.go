// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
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
	return newHoldTestWith(t, dirFunc(func(context.Context) ([]domain.Principal, error) {
		return []domain.Principal{{Principal: "agent-x", Kind: "agent"}}, nil
	}))
}

// newHoldTestWith uses dir as Hive's directory (nil: none). Its store has
// an instance whose workers run as flow-worker, routed by flow-router.
func newHoldTestWith(t *testing.T, dir domain.PrincipalDirectory) (*HoldControl, domain.Store) {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	pol, err := policy.Parse([]byte(`{
		"flow": [
			{"project": "*", "principals": ["alice", "adjutant", "agent-x", "mallory-svc", "flow-worker", "flow-router"], "capabilities": ["agent_control:hold", "agent_control:release", "agent_control:read"]},
			{"project": "*", "principals": ["adjutant"], "capabilities": ["agent_control:delegate"]},
			{"project": "*", "principals": ["bob"], "capabilities": ["agent_control:read"]},
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	authz := NewAuthzService(store, fixedPolicy{pol})
	ctx := context.Background()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_hold", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "team_1", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_hold_rt", InstanceID: "ins_hold", AdapterType: workflow.RuntimeAdapterType,
			Config: json.RawMessage(`{"worker_identity":["flow-worker"],"routing_agent":"flow-router"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	names := newReservedNames([]string{"adjutant", "mallory-svc"})
	if dir != nil {
		names.setDirectory(dir)
	}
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
		"worker key":                as("flow-worker", viaKey),
		"worker token":              as("flow-worker"),
		"routing agent key":         as("flow-router", viaKey),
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
	// Workers can't hold or release one another, or themselves.
	wh, _, err := hc.Create(as("alice"), &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hc.Create(as("flow-worker", viaKey), &flowv1.CreateHoldRequest{TargetKind: "worker", TargetId: "wkr_wi_2"}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("worker holding another worker = %v, want permission denied", err)
	}
	if _, err := hc.Release(as("flow-worker", viaKey), wh.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("worker Release = %v, want permission denied", err)
	}
	if wh.GetOrigin() != domain.HoldOriginFlow {
		t.Errorf("origin = %q, want flow", wh.GetOrigin())
	}
}

// Until Hive's agent list has loaded once, a key caller can't be told from
// an agent: holding and releasing answer "try again"; OIDC people go ahead.
func TestHolds_KeyCallerBeforeAgentsLoad(t *testing.T) {
	for name, dir := range map[string]domain.PrincipalDirectory{
		"no Hive": nil,
		"Hive down": dirFunc(func(context.Context) ([]domain.Principal, error) {
			return nil, errors.New("down")
		}),
	} {
		t.Run(name, func(t *testing.T) {
			hc, _ := newHoldTestWith(t, dir)
			req := &flowv1.CreateHoldRequest{TargetKind: "agent", TargetId: "agent-y"}
			if _, _, err := hc.Create(as("agent-x", viaKey), req); !errors.Is(err, errHoldCallerUnknown) {
				t.Errorf("key Create = %v, want caller unknown", err)
			}
			h, _, err := hc.Create(as("alice"), req)
			if err != nil {
				t.Fatalf("OIDC Create = %v", err)
			}
			if _, err := hc.Release(as("alice", viaKey), h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1}); !errors.Is(err, errHoldCallerUnknown) {
				t.Errorf("key Release = %v, want caller unknown", err)
			}
			if _, err := hc.Release(as("alice"), h.GetHoldId(), &flowv1.ReleaseHoldRequest{Generation: 1}); err != nil {
				t.Errorf("OIDC Release = %v", err)
			}
		})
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
