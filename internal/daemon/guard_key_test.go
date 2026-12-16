// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

type fixedPolicy struct{ *policy.Policy }

func (f fixedPolicy) Current() *policy.Policy { return f.Policy }

func TestGuardKeyIdentityPrefixes(t *testing.T) {
	rule := func(principal string, caps ...string) policy.Rule {
		return policy.Rule{Project: "*", Principals: []string{principal}, Capabilities: caps}
	}
	authz := NewAuthzService(nil, fixedPolicy{&policy.Policy{Flow: []policy.Rule{
		rule("human-sub", "*"),
		rule("local-worker-*", "work_item:read", "work_item:write"),
		rule("ops-*", policy.CapPolicyOperate),
		rule("minter", "bot:manage", "work_item:read", "work_item:write"),
		rule("operator", "bot:manage", policy.CapPolicyOperate),
	}}})

	for _, c := range []struct {
		caller, principal string
		ok                bool
	}{
		{"minter", "agent-1", true},
		{"minter", "human-sub", false},
		{"operator", "human-sub", false},
		{"human-sub", "human-sub", true},
		// A worker name gains rights only policy:operate could grant.
		{"minter", "local-worker-x", false},
		{"operator", "local-worker-x", true},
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
