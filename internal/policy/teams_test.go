// SPDX-License-Identifier: Apache-2.0
package policy

import "testing"

func TestTeamPrincipals(t *testing.T) {
	plain := &Policy{Flow: []Rule{
		{Project: "*", Principals: []string{"team:ops"}, Capabilities: []string{CapWorkItemRead}},
		{Project: "*", Principals: []string{"team:ops"}, Instances: []string{"ins_1"}, Capabilities: []string{CapWorkItemWrite}},
	}}
	p := plain.WithTeams(map[string][]TeamMember{"ops": {{Principal: "sub-1", Username: "ann"}, {Principal: "bot-1"}, {}}})
	if !plain.TeamsUnknown() || p.TeamsUnknown() || (&Policy{}).TeamsUnknown() {
		t.Error("TeamsUnknown is wrong")
	}
	for _, c := range []struct {
		name, subject, username string
		groups                  []string
		policy                  *Policy
		want                    bool
	}{
		{"by subject", "sub-1", "", nil, p, true},
		{"by username", "", "ann", nil, p, true},
		{"an agent", "bot-1", "", nil, p, true},
		{"someone else", "sub-2", "bob", nil, p, false},
		{"without a name", "", "", nil, p, false},
		{"named like the team", "team:ops", "team:ops", nil, p, false},
		{"a token group named like the team", "sub-2", "", []string{"ops", "team:ops"}, p, false},
		{"teams unknown", "sub-1", "ann", nil, plain, false},
	} {
		if got := c.policy.Can(c.subject, c.username, c.groups, CapWorkItemRead, ProjectRef{}, ProjectRef{}); got != c.want {
			t.Errorf("%s: Can = %v", c.name, got)
		}
		if got := c.policy.CanAnywhere(c.subject, c.username, c.groups, CapWorkItemRead, ProjectRef{}); got != c.want {
			t.Errorf("%s: CanAnywhere = %v", c.name, got)
		}
		if got := c.policy.InstanceRules().CanAnywhere(c.subject, c.username, c.groups, CapWorkItemWrite, ProjectRef{}); got != c.want {
			t.Errorf("%s: instance rules = %v", c.name, got)
		}
		if got := c.policy.Clone().WithoutInstanceRules().Can(c.subject, c.username, c.groups, CapWorkItemRead, ProjectRef{}, ProjectRef{}); got != c.want {
			t.Errorf("%s: clone = %v", c.name, got)
		}
	}

	people := &People{}
	people.Add("ann", Credential{Subject: "sub-1", Username: "ann"})
	people.Add("bob", Credential{Subject: "sub-2", Username: "bob"})
	people.Add("bot-1", Credential{Subject: "bot-1", External: true})
	eval := NewEvaluator(p, EvalOptions{People: people})
	for name, want := range map[string]string{"ann": "", "bob": deniedNoGrant, "bot-1": deniedNoGrant} {
		if d := eval.May(name, CapWorkItemRead); d.GetAllowed() != (want == "") || d.GetDeniedReason() != want {
			t.Errorf("eval %s: %v", name, d)
		}
	}
	if d := NewEvaluator(plain, EvalOptions{People: people}).May("ann", CapWorkItemRead); d.GetDeniedReason() != deniedTeamUnknown {
		t.Errorf("eval without teams: %v", d)
	}
}
