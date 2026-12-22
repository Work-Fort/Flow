// SPDX-License-Identifier: Apache-2.0
package policy_test

import (
	"fmt"
	"testing"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestMayGrant(t *testing.T) {
	ns := flowauth.Namespace{SubjectPrefix: "tester:", UsernamePrefix: "t-", GroupsPrefix: "crew:"}
	target := policy.ProjectRef{ID: "prj_1", Name: "feedback"}
	for _, c := range []struct {
		project, principal, capability string
		want                           bool
	}{
		{"feedback", "t-bob", "work_item:write", true},
		{"*", "tester:s2", "*", true},
		{"self", "tester:*", "work_item:write", true},
		{"prj_1", "te*", "work_item:write", true},
		{"feedback", "t-b*", "work_item:write", true},
		{"feedback", "*", "work_item:write", true},
		{"feedback", "group:crew:a", "work_item:write", true},
		{"feedback", "group:mixed", "work_item:write", true},
		{"feedback", "group:devs", "work_item:write", false},
		{"feedback", "group:none", "work_item:write", false},
		{"feedback", "dana", "work_item:write", false},
		{"feedback", "agent-*", "work_item:write", false},
		{"feedback", "t-bob", "work_item:read", false},
		{"core", "t-bob", "work_item:write", false},
	} {
		p, err := policy.Parse([]byte(fmt.Sprintf(`{"groups": {"mixed": ["dana", "t-bob"], "devs": ["dana"]},
			"flow": [{"project": %q, "principals": [%q], "capabilities": [%q]}]}`, c.project, c.principal, c.capability)))
		if err != nil {
			t.Fatal(err)
		}
		if got := p.MayGrant(ns, "work_item:write", target); got != c.want {
			t.Errorf("%+v = %v", c, got)
		}
	}
	if (*policy.Policy)(nil).MayGrant(ns, "work_item:write", target) {
		t.Error("nil policy grants")
	}
}
