// SPDX-License-Identifier: Apache-2.0
package policy

import "testing"

// Only a rule that names ceremony:deliver gives it: not "*", not being a
// bootstrap admin, and not having no policy at all.
func TestCeremonyDeliverMustBeNamed(t *testing.T) {
	for _, c := range []struct {
		name         string
		capabilities []string
		gives        bool
	}{
		{"named", []string{CapCeremonyDeliver}, true},
		{"star", []string{"*"}, false},
		{"the other ceremony capabilities", []string{CapCeremonyRequest, CapCeremonyLink, CapCeremonyRead}, false},
	} {
		p := &Policy{Flow: []Rule{{Project: "*", Principals: []string{"svc"}, Capabilities: c.capabilities}}}
		if got := p.Can("svc", "svc", nil, CapCeremonyDeliver, ProjectRef{}, ProjectRef{}); got != c.gives {
			t.Errorf("%s: Can = %v, want %v", c.name, got, c.gives)
		}
		people := &People{}
		people.Add("svc", Credential{Subject: "svc", Username: "svc"})
		opts := EvalOptions{People: people, Bootstrap: []string{"svc"}}
		if got := NewEvaluator(p, opts).May("svc", CapCeremonyDeliver).GetAllowed(); got != c.gives {
			t.Errorf("%s: eval = %v, want %v", c.name, got, c.gives)
		}
		if NewEvaluator(nil, opts).May("svc", CapCeremonyDeliver).GetAllowed() {
			t.Errorf("%s: allowed without a policy", c.name)
		}
	}
}
