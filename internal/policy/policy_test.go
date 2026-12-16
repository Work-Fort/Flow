// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"testing"
)

func TestParse_IgnoresSiblingSectionsAndValidatesFlow(t *testing.T) {
	raw := []byte(`{
		// Shared permissions.hujson with sibling keys ignored
		"channels": {"general": ["*"]},
		"hive": [{"team": "*", "principals": ["group:admin"], "capabilities": ["*"]}],
		"nexus": [{"node": "*", "principals": ["group:admin"], "capabilities": ["*"]}],
		"groups": {
			"admin": ["alice"],
			"agent-operations": ["agent-alpha"],
		},
		"flow": [
			{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"project": "self", "principals": ["group:agent-operations"], "capabilities": ["project:read", "work_item:read", "work_item:write"]},
			{"project": "app-*", "principals": ["bot-app"], "capabilities": ["audit:read"]},
		],
	}`)

	p, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(p.Groups) != 2 || len(p.Flow) != 3 {
		t.Fatalf("unexpected counts: groups=%d flow=%d", len(p.Groups), len(p.Flow))
	}

	// Admin via policy group.
	if !p.Can("sub-1", "alice", nil, "bot:manage", ProjectRef{Name: "any-proj"}, ProjectRef{}) {
		t.Error("alice should have global bot:manage")
	}
	// OIDC token group works too.
	if !p.Can("sub-2", "bob", []string{"admin"}, "project:write", ProjectRef{Name: "any-proj"}, ProjectRef{}) {
		t.Error("bob with OIDC admin group should have project:write")
	}
	// Self project match.
	if !p.Can("agent-alpha", "agent-alpha", nil, "work_item:write", ProjectRef{Name: "flow"}, ProjectRef{Name: "flow"}) {
		t.Error("agent-alpha should have work_item:write on own project")
	}
	// Self grants nothing across projects or when unassigned.
	if p.Can("agent-alpha", "agent-alpha", nil, "work_item:write", ProjectRef{Name: "other"}, ProjectRef{Name: "flow"}) {
		t.Error("agent-alpha should NOT have work_item:write on other project")
	}
	if p.Can("agent-alpha", "agent-alpha", nil, "work_item:read", ProjectRef{Name: "flow"}, ProjectRef{}) {
		t.Error("unassigned caller should NOT match project: self")
	}
	// Glob project match.
	if !p.Can("bot-app", "bot-app", nil, "audit:read", ProjectRef{Name: "app-web"}, ProjectRef{}) {
		t.Error("bot-app should match app-*")
	}
	if p.Can("bot-app", "bot-app", nil, "audit:read", ProjectRef{Name: "other"}, ProjectRef{}) {
		t.Error("bot-app should not match other")
	}
	// Default deny.
	if p.Can("stranger", "stranger", nil, "project:read", ProjectRef{Name: "flow"}, ProjectRef{}) {
		t.Error("stranger should be denied")
	}
}

func TestParse_RejectsInvalidRules(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"unknown capability", `{"flow": [{"project": "*", "principals": ["alice"], "capabilities": ["nope"]}]}`},
		{"unknown field in rule", `{"flow": [{"project": "*", "team": "*", "principals": ["alice"], "capabilities": ["*"]}]}`},
		{"empty project", `{"flow": [{"project": "", "principals": ["alice"], "capabilities": ["*"]}]}`},
		{"empty principals", `{"flow": [{"project": "*", "principals": [], "capabilities": ["*"]}]}`},
		{"empty capabilities", `{"flow": [{"project": "*", "principals": ["alice"], "capabilities": []}]}`},
		{"bad group prefix", `{"flow": [{"project": "*", "principals": ["group:"], "capabilities": ["*"]}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.raw)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestRunTests(t *testing.T) {
	pol, err := Parse([]byte(`{
		"groups": {"admin": ["alice"], "ops": ["agent-1"]},
		"flow": [
			{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
			{"project": "self", "principals": ["group:ops"], "capabilities": ["work_item:read", "work_item:write"]},
		]
	}`))
	if err != nil {
		t.Fatal(err)
	}

	results, err := RunTests(pol, []byte(`{
		"tests": [
			{"name": "admin global", "username": "alice", "project": "flow", "capability": "bot:manage", "expect": "allow"},
			{"name": "ops self write", "username": "agent-1", "caller_project": "flow", "project": "flow", "capability": "work_item:write", "expect": "allow"},
			{"name": "ops cross project", "username": "agent-1", "caller_project": "flow", "project": "hive", "capability": "work_item:write", "expect": "deny"},
			{"name": "ops unassigned self", "username": "agent-1", "project": "flow", "capability": "work_item:read", "expect": "deny"}
		]
	}`))
	if err != nil {
		t.Fatalf("RunTests: %v", err)
	}
	for _, r := range results {
		if !r.Passed {
			t.Errorf("test %q failed: got=%s want=%s", r.Name, r.Got, r.Want)
		}
	}
}
