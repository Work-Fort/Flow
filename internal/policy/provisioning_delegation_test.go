// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"slices"
	"testing"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// Only a rule with the literal capability, an exact service and one team by its
// ID lets a service set up or clean up projects for a person, and eval says the
// same.
func TestProvisioningDelegationRules(t *testing.T) {
	team := ProjectRef{Team: "tm_a"}
	svc := []string{"svc"}
	for _, capability := range []string{CapProvisioningDelegateCreate, CapProvisioningDelegateCleanup} {
		other := CapProvisioningDelegateCreate
		if capability == other {
			other = CapProvisioningDelegateCleanup
		}
		caps := []string{capability}
		for _, c := range []struct {
			name  string
			rule  Rule
			on    ProjectRef
			gives bool
			valid bool
		}{
			{"team", Rule{Project: "team:tm_a", Principals: svc, Capabilities: caps}, team, true, true},
			{"other team", Rule{Project: "team:tm_b", Principals: svc, Capabilities: caps}, team, false, true},
			{"longer ID", Rule{Project: "team:tm_a", Principals: svc, Capabilities: caps}, ProjectRef{Team: "tm_ab"}, false, true},
			{"the other operation", Rule{Project: "team:tm_a", Principals: svc, Capabilities: []string{other}}, team, false, true},
			{"legacy", Rule{Project: "*", Principals: svc, Capabilities: []string{CapProvisioningDelegate}}, team, false, true},
			{"legacy on the team", Rule{Project: "team:tm_a", Principals: svc, Capabilities: []string{CapProvisioningDelegate}}, team, false, false},
			{"star", Rule{Project: "*", Principals: svc, Capabilities: []string{"*"}}, team, false, true},
			{"star on the team", Rule{Project: "team:tm_a", Principals: svc, Capabilities: []string{"*"}}, team, false, false},
			{"super admin", Rule{Project: "*", Principals: svc, Capabilities: []string{CapPolicySuperAdmin}}, team, false, true},
			{"all projects", Rule{Project: "*", Principals: svc, Capabilities: caps}, team, false, false},
			{"all projects, no target", Rule{Project: "*", Principals: svc, Capabilities: caps}, ProjectRef{}, false, false},
			{"no target", Rule{Project: "team:tm_a", Principals: svc, Capabilities: caps}, ProjectRef{}, false, true},
			{"no team", Rule{Project: "team:", Principals: svc, Capabilities: caps}, ProjectRef{}, false, false},
			{"team pattern", Rule{Project: "team:tm_*", Principals: svc, Capabilities: caps}, team, false, false},
			{"every team", Rule{Project: "team:*", Principals: svc, Capabilities: caps}, team, false, false},
			{"bare ID", Rule{Project: "tm_a", Principals: svc, Capabilities: caps}, team, false, false},
			{"own project", Rule{Project: "self", Principals: svc, Capabilities: caps}, team, false, false},
			{"project ID", Rule{Project: "prj_1", Principals: svc, Capabilities: caps}, ProjectRef{ID: "prj_1"}, false, false},
			{"agent", Rule{Project: "agent:tm_a", Principals: svc, Capabilities: caps}, ProjectRef{Agent: "tm_a"}, false, false},
			{"project named like the team", Rule{Project: "team:tm_a", Principals: svc, Capabilities: caps}, ProjectRef{ID: "prj_1", Name: "team:tm_a"}, false, true},
			{"everyone", Rule{Project: "team:tm_a", Principals: []string{"*"}, Capabilities: caps}, team, false, false},
			{"prefix", Rule{Project: "team:tm_a", Principals: []string{"sv*"}, Capabilities: caps}, team, false, false},
			{"group", Rule{Project: "team:tm_a", Principals: []string{"group:g"}, Capabilities: caps}, team, false, false},
			{"team of callers", Rule{Project: "team:tm_a", Principals: []string{"team:t"}, Capabilities: caps}, team, false, false},
		} {
			p := (&Policy{Groups: map[string][]string{"g": svc}, Flow: []Rule{c.rule}}).
				WithTeams(map[string][]TeamMember{"t": {{Principal: "svc", Username: "svc"}}})
			if got := p.Can("svc", "svc", []string{"g"}, capability, c.on, c.on); got != c.gives {
				t.Errorf("%s, %s: Can = %v, want %v", capability, c.name, got, c.gives)
			}
			people := &People{}
			people.Add("svc", Credential{Subject: "svc", Username: "svc", Groups: []string{"g"}})
			eval := NewEvaluator(p, EvalOptions{
				People: people, Bootstrap: svc, Target: c.on, ProjectOf: func(Credential) ProjectRef { return c.on },
			})
			if got := eval.May("svc", capability).GetAllowed(); got != c.gives {
				t.Errorf("%s, %s: eval = %v, want %v", capability, c.name, got, c.gives)
			}
			if err := p.ValidateForWrite(); (err == nil) != c.valid {
				t.Errorf("%s, %s: ValidateForWrite = %v, want valid %v", capability, c.name, err, c.valid)
			}
			// Stored rules keep loading.
			if err := p.Validate(); err != nil {
				t.Errorf("%s, %s: Validate = %v", capability, c.name, err)
			}
		}
	}
	if !slices.Contains(deprecatedCapabilities, CapProvisioningDelegate) {
		t.Error("provisioning:delegate is not deprecated")
	}
}

// A rule for one team survives the shared form that the editor saves, and a
// policy test can ask about it.
func TestTeamTargetRules(t *testing.T) {
	p := &Policy{Flow: []Rule{{ID: "r", Project: "team:tm_a", Principals: []string{"svc"}, Capabilities: []string{CapProvisioningDelegateCreate}}}}
	pr, err := proposeDraft(p, &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Policy{Policy: p.Shared()}})
	if err != nil || hasErrors(pr.issues) {
		t.Fatalf("propose: %v, %v", err, pr.issues)
	}
	if got := pr.policy.Flow; len(got) != 1 || got[0].Project != "team:tm_a" {
		t.Errorf("rules after a save = %+v", got)
	}
	results, err := RunTests(p, []byte(`{"tests": [
		{"name": "own team", "subject": "svc", "capability": "provisioning:delegate_create", "project": "team:tm_a", "expect": "allow"},
		{"name": "other team", "subject": "svc", "capability": "provisioning:delegate_create", "project": "team:tm_b", "expect": "deny"},
		{"name": "cleanup", "subject": "svc", "capability": "provisioning:delegate_cleanup", "project": "team:tm_a", "expect": "deny"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if !r.Passed || r.Warning != "" {
			t.Errorf("%s = %+v", r.Name, r)
		}
	}
}
