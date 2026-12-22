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
