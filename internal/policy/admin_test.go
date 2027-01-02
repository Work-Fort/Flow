// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"slices"
	"testing"
)

// An admin has every capability but policy:super_admin, and a super admin that one
// too, without a rule that lists them. Only those that must be named are left out.
func TestAdminImpliesAllNonSuperAdminCapabilities(t *testing.T) {
	// An upgrade adds a capability, and nobody edits the policy.
	const future = "future_feature:write"
	KnownCapabilities[future] = struct{}{}
	sharedByCapability[future] = sharedCapability{capability: future, privileged: true, byProject: true}
	t.Cleanup(func() {
		delete(KnownCapabilities, future)
		delete(sharedByCapability, future)
	})

	explicitOnly := []string{
		CapWorkerLeaseRead, CapCeremonyDeliver, CapPeerIntake, CapProvisioningDelegate, CapProvisioningDelegateCreate,
		CapProvisioningDelegateCleanup, CapAgentControlDelegate, CapAgentControlDelegateHold, CapAgentControlDelegateRelease,
	}
	for c := range KnownCapabilities {
		if named := slices.Contains(explicitOnly, c); named != mustBeNamed(c) {
			t.Errorf("mustBeNamed(%s) = %v, want %v", c, !named, named)
		}
	}
	for _, c := range []string{
		CapSettingsRead, CapSettingsWrite, "project:write", "instance:write", "template:write", CapWorkItemWrite,
		"forge:merge", "bot:manage", "audit:read", CapPolicyRead, CapPolicyOperate, CapWakeResourceShare, future,
	} {
		if _, known := KnownCapabilities[c]; !known || mustBeNamed(c) {
			t.Errorf("%s is not a capability that an admin gets", c)
		}
	}

	flow := ProjectRef{ID: "prj_1", Name: "flow"}
	inInstance := flow
	inInstance.Instance = InstanceRef{ID: "ins_1", Key: "one"}
	for _, who := range []struct {
		name, holds string
		super       bool
	}{{"alice", CapPolicyOperate, false}, {"root", CapPolicySuperAdmin, true}} {
		p := &Policy{Flow: []Rule{{Project: "*", Principals: []string{who.name}, Capabilities: []string{who.holds}}}}
		if err := p.Validate(); err != nil {
			t.Fatal(err)
		}
		for c := range KnownCapabilities {
			want := !slices.Contains(explicitOnly, c) && (who.super || c != CapPolicySuperAdmin)
			for _, target := range []ProjectRef{{}, flow, inInstance, {Agent: "agt_1"}, {Team: "tm_1"}} {
				if got := p.Can(who.name, who.name, nil, c, target, ProjectRef{}); got != want {
					t.Errorf("%s: Can(%s) on %+v = %v, want %v", who.name, c, target, got, want)
				}
				if got := NewEvaluator(p, EvalOptions{Target: target}).May(who.name, c).GetAllowed(); got != want {
					t.Errorf("%s: eval of %s on %+v = %v, want %v", who.name, c, target, got, want)
				}
				if p.Can("bob", "bob", nil, c, target, ProjectRef{}) {
					t.Errorf("bob has %s", c)
				}
			}
			if got := p.CanAnywhere(who.name, who.name, nil, c, ProjectRef{}); got != want {
				t.Errorf("%s: CanAnywhere(%s) = %v, want %v", who.name, c, got, want)
			}
			if got := NewEvaluator(p, EvalOptions{Anywhere: true}).May(who.name, c).GetAllowed(); got != want {
				t.Errorf("%s: eval of %s anywhere = %v, want %v", who.name, c, got, want)
			}
			for _, h := range NewEvaluator(p, EvalOptions{}).hits(c) {
				if h.super != who.super {
					t.Errorf("%s: the rule is for super admins: %v, want %v", who.name, h.super, who.super)
				}
			}
		}
	}
}

// In a rule for some projects or instances, the policy capabilities include only
// what they always did.
func TestScopedAdminImpliesNothingNew(t *testing.T) {
	for _, r := range []Rule{{Project: "flow"}, {Project: "prj_1"}, {Project: "self"}, {Project: "fl*"}, {Project: "*", Instances: []string{"ins_1"}}} {
		for holds, included := range map[string][]string{
			CapPolicyOperate:    {CapPolicyRead, CapPolicyOperate},
			CapPolicySuperAdmin: {CapPolicyRead, CapPolicyOperate, CapPolicySuperAdmin},
		} {
			r.Capabilities = []string{holds}
			for c := range KnownCapabilities {
				if want := !r.limited() && slices.Contains(included, c); r.gives(c) != want {
					t.Errorf("%s on %s %v gives %s: %v, want %v", holds, r.Project, r.Instances, c, !want, want)
				}
			}
		}
	}
}
