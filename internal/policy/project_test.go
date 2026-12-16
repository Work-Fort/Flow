// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"strings"
	"testing"
)

func TestCanMatchesProjectByIDOrName(t *testing.T) {
	flow := ProjectRef{ID: "prj_75d5508a", Name: "flow"}
	renamed := ProjectRef{ID: flow.ID, Name: "flow-2"}
	// Created before such names were refused: named like the ID of flow.
	impostor := ProjectRef{ID: "prj_bbbbbbbb", Name: flow.ID}

	for _, c := range []struct {
		name, rule     string
		target, caller ProjectRef
		want           bool
	}{
		{"by ID", flow.ID, flow, ProjectRef{}, true},
		{"by name", "flow", flow, ProjectRef{}, true},
		{"other ID", "prj_00000000", flow, ProjectRef{}, false},
		{"ID rule survives a rename", flow.ID, renamed, ProjectRef{}, true},
		{"name rule stops at a rename", "flow", renamed, ProjectRef{}, false},
		{"name pattern", "fl*", flow, ProjectRef{}, true},
		{"name pattern does not match the ID", "p*", flow, ProjectRef{}, false},
		{"one-character pattern does not match the ID", "?rj_75d5508a", flow, ProjectRef{}, false},
		{"pattern on an ID", "prj_*", flow, ProjectRef{}, false},
		{"pattern on part of an ID", "prj_75d5508?", flow, ProjectRef{}, false},
		{"ID-like name gains no ID rule", flow.ID, impostor, ProjectRef{}, false},
		{"ID-like name by its own ID", impostor.ID, impostor, ProjectRef{}, true},
		{"unresolved ID-like name", flow.ID, ProjectRef{Name: flow.ID}, ProjectRef{}, false},
		{"ID rule on a global operation", flow.ID, ProjectRef{}, ProjectRef{}, false},
		{"star on a project", "*", flow, ProjectRef{}, true},
		{"star on an unloadable project", "*", ProjectRef{}, ProjectRef{}, true},
		{"star pattern is not star", "**", ProjectRef{}, ProjectRef{}, false},
		{"self by ID", "self", renamed, flow, true},
		{"self with the same name but another ID", "self", flow, ProjectRef{ID: "prj_cccccccc", Name: "flow"}, false},
		{"self by name without an ID", "self", flow, ProjectRef{Name: "flow"}, true},
		{"self is not fooled by an ID-like name", "self", flow, impostor, false},
		{"self with an unresolved ID as name", "self", flow, ProjectRef{Name: flow.ID}, false},
		{"self without a caller project", "self", flow, ProjectRef{}, false},
		{"self on a global operation", "self", ProjectRef{}, ProjectRef{}, false},
	} {
		p := &Policy{Flow: []Rule{{Project: c.rule, Principals: []string{"bob"}, Capabilities: []string{"work_item:read"}}}}
		if got := p.Can("bob", "", nil, "work_item:read", c.target, c.caller); got != c.want {
			t.Errorf("%s: rule %q on %+v (caller %+v) = %v, want %v", c.name, c.rule, c.target, c.caller, got, c.want)
		}
	}
}

func TestRunTestsProjectID(t *testing.T) {
	doc := func(projects ...string) *Policy {
		p := &Policy{}
		for _, pr := range projects {
			p.Flow = append(p.Flow, Rule{Project: pr, Principals: []string{"bob"}, Capabilities: []string{"work_item:read"}})
		}
		return p
	}
	for _, c := range []struct {
		name, fields string
		pol          *Policy
		got, warning string
	}{
		{"both, rule by ID", `"project":"flow","project_id":"prj_1"`, doc("prj_1"), "allow", ""},
		{"both, rule by name", `"project":"flow","project_id":"prj_1"`, doc("flow"), "allow", ""},
		{"ID given as name", `"project":"prj_1"`, doc("prj_1"), "deny", "no project_id"},
		{"name only, rules by ID", `"project":"flow"`, doc("flow", "prj_1"), "allow", "no project_id"},
		{"name only, no rules by ID", `"project":"flow"`, doc("flow", "*", "self"), "allow", ""},
		{"ID only, rules by name", `"project_id":"prj_1"`, doc("flow", "prj_1"), "allow", "no project (name)"},
		{"ID only, no rules by name", `"project_id":"prj_1"`, doc("prj_1", "*", "self"), "allow", ""},
		{"ID only, self", `"project_id":"prj_1","caller_project":"flow"`, doc("self"), "deny", "no project (name)"},
		{"global", `"project":""`, doc("flow", "prj_1"), "deny", ""},
	} {
		res, err := RunTests(c.pol, []byte(`{"tests":[{"username":"bob","capability":"work_item:read","expect":"allow",`+c.fields+`}]}`))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if r := res[0]; r.Got != c.got || (c.warning == "") != (r.Warning == "") || !strings.Contains(r.Warning, c.warning) {
			t.Errorf("%s: got=%s warning=%q, want %s with %q", c.name, r.Got, r.Warning, c.got, c.warning)
		}
	}
	if _, err := RunTests(doc("flow"), []byte(`{"tests":[{"project_id":"flow","capability":"work_item:read","expect":"deny"}]}`)); err == nil {
		t.Error("a project_id that is no ID was accepted")
	}
}
