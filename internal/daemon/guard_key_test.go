// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
)

type fixedPolicy struct{ *policy.Policy }

func (f fixedPolicy) Current() *policy.Policy { return f.Policy }

func TestGuardKeyIdentityRights(t *testing.T) {
	rule := func(principal string, caps ...string) policy.Rule {
		return policy.Rule{Project: "*", Principals: []string{principal}, Capabilities: caps}
	}
	authz := NewAuthzService(nil, fixedPolicy{&policy.Policy{Flow: []policy.Rule{
		rule("human-sub", "*"),
		rule("local-worker-*", "work_item:read", "work_item:write"),
		rule("ops-*", policy.CapPolicyOperate),
		rule("minter", "bot:manage", "work_item:read", "work_item:write"),
		rule("operator", "bot:manage", policy.CapPolicyOperate),
		// Rights that everyone has do not count.
		rule("*", "project:read"),
	}}})

	for _, c := range []struct {
		caller, principal string
		ok                bool
	}{
		{"minter", "agent-1", true},
		{"operator", "agent-1", true},
		{"operator", "minter", false},
		{"operator", "bot_1", false},
		{"minter", "human-sub", false},
		{"operator", "human-sub", false},
		{"human-sub", "human-sub", true},
		// Names with rights, here through a prefix, are for super admins.
		{"minter", "local-worker-x", false},
		{"operator", "local-worker-x", false},
		{"human-sub", "local-worker-x", true},
		// Names under a protected prefix are protected themselves.
		{"minter", "ops-new", false},
		{"operator", "ops-new", false},
		{"operator", "ops-*", false},
		{"human-sub", "ops-new", true},
	} {
		ctx := flowauth.ContextWithIdentity(context.Background(), flowauth.Identity{Subject: c.caller, Username: c.caller})
		err := authz.GuardKeyIdentity(ctx, c.principal, policy.ProjectRef{}, nil)
		if c.ok && err != nil || !c.ok && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s minting %s: err = %v, want ok=%v", c.caller, c.principal, err, c.ok)
		}
	}
}

// A key for someone Flow or Hive knows is for super admins, whatever they may do.
func TestGuardKeyIdentityExisting(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	revoked := time.Now()
	if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: "k1", Name: "k", Principal: "keyed", KeyHash: "h", RevokedAt: &revoked}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: domain.AuditEventAgentClaimed, AgentID: "worked"}); err != nil {
		t.Fatal(err)
	}
	pol := fixedPolicy{&policy.Policy{
		Groups: map[string][]string{"idle": {"member"}},
		Flow:   []policy.Rule{{Project: "*", Principals: []string{"operator"}, Capabilities: []string{"bot:manage", policy.CapPolicyOperate}}},
	}}
	dir := &fakeDirectory{list: []domain.Principal{{Kind: "user", Principal: "sub-ann", Username: "ann"}, {Kind: "agent", Principal: "ag_1"}}}
	guard := func(d domain.PrincipalDirectory, caller, principal string) error {
		authz := NewAuthzService(store, pol, "boss").WithKnownPrincipals(d, []string{"adjutant"})
		return authz.GuardKeyIdentity(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: caller, Username: caller}), principal, policy.ProjectRef{}, nil)
	}
	for _, name := range []string{"keyed", "KEYED", "worked", "member", "ann", "Ann", "sub-ann", "ag_1", "adjutant", "system:x"} {
		if err := guard(dir, "operator", name); !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("operator minting %s: %v, want denied", name, err)
		}
		if err := guard(dir, "boss", name); err != nil {
			t.Errorf("super admin minting %s: %v", name, err)
		}
	}
	for name, d := range map[string]domain.PrincipalDirectory{"hive": dir, "no hive": nil, "no directory": &fakeDirectory{err: domain.ErrNotFound}} {
		if err := guard(d, "operator", "fresh"); err != nil {
			t.Errorf("%s: minting a new identity: %v", name, err)
		}
	}
	// Without an answer nobody knows whether the name is new.
	if err := guard(&fakeDirectory{err: domain.ErrRuntimeUnavailable}, "operator", "fresh"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("hive down: %v", err)
	}
}
