// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"strings"
	"testing"
)

func TestCanAnywhere(t *testing.T) {
	p, err := Parse([]byte(`{"groups": {"devs": ["dev"]}, "flow": [
		{"project": "prj_1", "principals": ["group:devs"], "capabilities": ["agent:read"]},
		{"project": "app-*", "principals": ["group:tok"], "capabilities": ["*"]},
		{"project": "self", "principals": ["agent"], "capabilities": ["agent:read"]},
		{"project": "*", "principals": ["reader"], "capabilities": ["work_item:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user, group, own string
		want             bool
	}{
		{"dev", "", "", true}, {"x", "tok", "", true}, {"agent", "", "flow", true},
		{"agent", "", "", false}, {"reader", "", "flow", false}, {"t-dev", "", "", false},
	} {
		if got := p.CanAnywhere(c.user, c.user, []string{c.group}, "agent:read", ProjectRef{Name: c.own}); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
	if (*Policy)(nil).CanAnywhere("a", "a", nil, "agent:read", ProjectRef{}) || p.CanAnywhere("dev", "dev", nil, "nope", ProjectRef{}) {
		t.Error("nil policy or unknown capability allowed")
	}
	if p.Flow[0].Project != "prj_1" {
		t.Error("policy was changed")
	}
}

func TestWildcardWarnings(t *testing.T) {
	p := &Policy{Flow: []Rule{
		{Project: "a", Principals: []string{"x*", "group:g", "kaz"}, Capabilities: []string{"*"}},
		{ID: "open", Project: "b", Principals: []string{"kaz", "*"}, Capabilities: []string{"project:read", "agent:read"}},
	}}
	got := p.WildcardWarnings()
	if len(got) != 1 || !strings.HasPrefix(got[0], `flow[1] (open) grants project:read, agent:read on project "b"`) {
		t.Fatalf("warnings = %q", got)
	}
}

func TestPrivilegedTeamWarnings(t *testing.T) {
	p := &Policy{Flow: []Rule{
		{Project: "*", Principals: []string{"team:flow"}, Capabilities: []string{CapWorkItemRead, CapWorkItemWrite}},
		{Project: "*", Principals: []string{"kaz", "group:g", "*"}, Capabilities: []string{"*", "audit:read"}},
		{ID: "mixed", Project: "app", Principals: []string{"kaz", "team:flow", "team:ops"}, Capabilities: []string{CapWorkItemRead, "audit:read", "forge:merge"}},
		{Project: "*", Principals: []string{"team:flow"}, Capabilities: []string{"*"}},
	}}
	got := p.PrivilegedTeamWarnings()
	if len(got) != 2 || !strings.HasPrefix(got[0], `flow[2] (mixed) grants audit:read, forge:merge on project "app" to team:flow, team:ops: `) ||
		!strings.HasPrefix(got[1], `flow[3] grants * on project "*" to team:flow: `) {
		t.Fatalf("warnings = %q", got)
	}
	for _, c := range sharedCapabilities {
		p := &Policy{Flow: []Rule{{Project: "*", Principals: []string{"team:flow"}, Capabilities: []string{c.capability}}}}
		if got := p.PrivilegedTeamWarnings(); (len(got) == 1) != c.privileged {
			t.Errorf("%s: warnings = %q", c.capability, got)
		}
	}
	if got := (*Policy)(nil).PrivilegedTeamWarnings(); got != nil {
		t.Errorf("nil policy: warnings = %q", got)
	}
}
