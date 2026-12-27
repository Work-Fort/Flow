// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"testing"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

// Only a rule with the literal capability, an exact service and one immutable
// target lets a service hold or release for a person, and eval says the same.
func TestHoldDelegationRules(t *testing.T) {
	flow, agent := ProjectRef{ID: "prj_1", Name: "flow"}, ProjectRef{Agent: "agt-1"}
	hold := []string{CapAgentControlDelegateHold}
	for _, c := range []struct {
		name  string
		rule  Rule
		on    ProjectRef
		gives bool
		valid bool
	}{
		{"project ID", Rule{Project: "prj_1", Principals: []string{"svc"}, Capabilities: hold}, flow, true, true},
		{"agent", Rule{Project: "agent:agt-1", Principals: []string{"svc"}, Capabilities: hold}, agent, true, true},
		{"other project", Rule{Project: "prj_2", Principals: []string{"svc"}, Capabilities: hold}, flow, false, true},
		{"other agent", Rule{Project: "agent:agt-2", Principals: []string{"svc"}, Capabilities: hold}, agent, false, true},
		{"the other operation", Rule{Project: "prj_1", Principals: []string{"svc"}, Capabilities: []string{CapAgentControlDelegateRelease}}, flow, false, true},
		{"legacy", Rule{Project: "prj_1", Principals: []string{"svc"}, Capabilities: []string{CapAgentControlDelegate}}, flow, false, true},
		{"star", Rule{Project: "*", Principals: []string{"svc"}, Capabilities: []string{"*"}}, flow, false, true},
		{"all projects", Rule{Project: "*", Principals: []string{"svc"}, Capabilities: hold}, flow, false, false},
		{"all projects, agent", Rule{Project: "*", Principals: []string{"svc"}, Capabilities: hold}, agent, false, false},
		{"project name", Rule{Project: "flow", Principals: []string{"svc"}, Capabilities: hold}, flow, false, false},
		{"own project", Rule{Project: "self", Principals: []string{"svc"}, Capabilities: hold}, flow, false, false},
		{"agent pattern", Rule{Project: "agent:*", Principals: []string{"svc"}, Capabilities: hold}, agent, false, false},
		{"no agent", Rule{Project: "agent:", Principals: []string{"svc"}, Capabilities: hold}, ProjectRef{}, false, false},
		{"agent with everything", Rule{Project: "agent:agt-1", Principals: []string{"svc"}, Capabilities: []string{"*"}}, agent, false, false},
		{"everyone", Rule{Project: "prj_1", Principals: []string{"*"}, Capabilities: hold}, flow, false, false},
		{"prefix", Rule{Project: "prj_1", Principals: []string{"sv*"}, Capabilities: hold}, flow, false, false},
		{"group", Rule{Project: "prj_1", Principals: []string{"group:g"}, Capabilities: hold}, flow, false, false},
		{"team", Rule{Project: "prj_1", Principals: []string{"team:t"}, Capabilities: hold}, flow, false, false},
	} {
		p := (&Policy{Groups: map[string][]string{"g": {"svc"}}, Flow: []Rule{c.rule}}).
			WithTeams(map[string][]TeamMember{"t": {{Principal: "svc", Username: "svc"}}})
		if got := p.Can("svc", "svc", []string{"g"}, CapAgentControlDelegateHold, c.on, c.on); got != c.gives {
			t.Errorf("%s: Can = %v, want %v", c.name, got, c.gives)
		}
		people := &People{}
		people.Add("svc", Credential{Subject: "svc", Username: "svc", Groups: []string{"g"}})
		eval := NewEvaluator(p, EvalOptions{
			People: people, Bootstrap: []string{"svc"}, Target: c.on, ProjectOf: func(Credential) ProjectRef { return c.on },
		})
		if got := eval.May("svc", CapAgentControlDelegateHold).GetAllowed(); got != c.gives {
			t.Errorf("%s: eval = %v, want %v", c.name, got, c.gives)
		}
		if err := p.ValidateForWrite(); (err == nil) != c.valid {
			t.Errorf("%s: ValidateForWrite = %v, want valid %v", c.name, err, c.valid)
		}
		// Stored rules keep loading.
		if err := p.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", c.name, err)
		}
	}
}

// A rule for one agent covers holds of that agent only, for people too, and
// survives the shared form that the editor saves.
func TestAgentTargetRules(t *testing.T) {
	p := &Policy{Flow: []Rule{{ID: "r", Project: "agent:agt-1", Principals: []string{"ann"}, Capabilities: []string{CapAgentControlHold}}}}
	for _, c := range []struct {
		target ProjectRef
		want   bool
	}{
		{ProjectRef{Agent: "agt-1"}, true}, {ProjectRef{Agent: "agt-10"}, false}, {ProjectRef{}, false},
		{ProjectRef{ID: "prj_1", Name: "agent:agt-1"}, false},
	} {
		if got := p.Can("ann", "ann", nil, CapAgentControlHold, c.target, ProjectRef{}); got != c.want {
			t.Errorf("Can on %+v = %v, want %v", c.target, got, c.want)
		}
	}
	pr, err := proposeDraft(p, &policyv1.PolicyDraft{Source: &policyv1.PolicyDraft_Policy{Policy: p.Shared()}})
	if err != nil || hasErrors(pr.issues) {
		t.Fatalf("propose: %v, %v", err, pr.issues)
	}
	if got := pr.policy.Flow; len(got) != 1 || got[0].Project != "agent:agt-1" {
		t.Errorf("rules after a save = %+v", got)
	}
}
