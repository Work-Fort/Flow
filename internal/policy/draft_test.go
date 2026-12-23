// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
)

const commentedDoc = `// file header
{
	// about combine
	"combine": [{"repo": "*"}], // combine line
	// above groups
	"groups": { // groups line
		// the people
		"admin": [
			"kaz", // the boss
			"ana",
		], // admin line
		// gone soon
		"old": ["x"],
	},
	"flow": [
		// everything
		{"id": "all", "project": "*", "principals": ["group:admin"], "capabilities": ["*"]}, // all line
		// no id
		{"project": "flow", "principals": ["ops"], "capabilities": ["*"]},
		/* writers */
		{
			"id": "w", // inside
			"project": "app*",
			"principals": ["bot"], // who
			// what
			"capabilities": ["work_item:write"],
		},
	],
	"mystery": {"a": 1 /* one */},
	// the end
}
`

func grant(permission string, scope ...string) *policyv1.Grant {
	g := &policyv1.Grant{Permission: permission}
	for i := 0; i < len(scope); i += 2 {
		if g.Scope == nil {
			g.Scope = map[string]string{}
		}
		g.Scope[scope[i]] = scope[i+1]
	}
	return g
}

// edited saves doc over p like a structured draft.
func edited(t *testing.T, p *Policy, doc *policyv1.Policy) (*Policy, uint32) {
	t.Helper()
	pr := proposeShared(p, doc)
	if hasErrors(pr.issues) {
		t.Fatalf("issues: %v", pr.issues)
	}
	pr.policy.normalize()
	source, dropped, err := updateSource(p.source, pr.policy, pr.modeled)
	if err != nil {
		t.Fatal(err)
	}
	pr.policy.setSource(source)
	return pr.policy, dropped
}

func wantText(t *testing.T, source string, kept, gone []string) {
	t.Helper()
	for _, s := range kept {
		if !strings.Contains(source, s) {
			t.Errorf("lost %q:\n%s", s, source)
		}
	}
	for _, s := range gone {
		if strings.Contains(source, s) {
			t.Errorf("kept %q:\n%s", s, source)
		}
	}
}

func TestStructuredDraftKeepsKeysAndComments(t *testing.T) {
	p, err := Parse([]byte(commentedDoc))
	if err != nil {
		t.Fatal(err)
	}

	// Unchanged. Dropped: header, above groups, groups line, no id, the end.
	next, dropped := edited(t, p, p.Shared())
	if dropped != 5 {
		t.Errorf("dropped %d, want 5", dropped)
	}
	wantText(t, string(next.source),
		[]string{"about combine", "combine line", "the people", "the boss", "admin line", "gone soon", "everything", "all line", "writers", "inside", "who", "what", "one", `"mystery"`, `"combine"`},
		[]string{"file header", "above groups", "groups line", "no id", "the end"})
	// "*" stays "*", also for one project.
	if r := next.Flow[1]; r.Project != "flow" || !slices.Equal(r.Capabilities, []string{"*"}) || r.ID == "" {
		t.Errorf("scoped * = %+v", r)
	}

	// Edit what has comments: they all stay, wherever they were.
	doc := p.Shared()
	doc.Groups = doc.Groups[:1]
	doc.Groups[0].Members = []string{"ana", "new"}
	doc.Rules[2].Principals = []string{"robot"}
	doc.Rules[2].Grants = []*policyv1.Grant{grant("flow:work_item:read", "project", "x")}
	next, dropped = edited(t, p, doc)
	if dropped != 6 {
		t.Errorf("dropped %d, want 6", dropped)
	}
	wantText(t, string(next.source), []string{"the people", "the boss", "admin line", "writers", "inside", "who", "what", `"mystery"`}, []string{"gone soon", "app*"})
	if doc.Rules[1].Id = next.Flow[1].ID; !proto.Equal(next.Shared(), doc) {
		t.Errorf("saved %v\nwant %v", next.Shared(), doc)
	}

	// Editing the result again changes nothing more.
	again, dropped := edited(t, next, next.Shared())
	if string(again.source) != string(next.source) || dropped != 0 {
		t.Errorf("not stable, dropped %d:\n%s", dropped, again.source)
	}
}

func TestStructuredDraftForms(t *testing.T) {
	const ins1, ins2 = "ins_11111111", "ins_22222222"
	for _, c := range []struct {
		name   string
		grants []*policyv1.Grant
		want   []Rule
	}{
		{"bare star", []*policyv1.Grant{grant("*")}, []Rule{{Project: "*", Capabilities: []string{"*"}}}},
		{"star for every project", []*policyv1.Grant{grant("*", "project", "*")}, []Rule{{Project: "*", Capabilities: []string{"*"}}}},
		{"one project", []*policyv1.Grant{grant("flow:project:read", "project", "a"), grant("flow:audit:read", "project", "a")},
			[]Rule{{Project: "a", Capabilities: []string{"project:read", "audit:read"}}}},
		{"other names", []*policyv1.Grant{grant("flow:runtime_agents:write"), grant("project:read")},
			[]Rule{{Project: "*", Capabilities: []string{"runtime:agents:write", "project:read"}}}},
		{"two projects", []*policyv1.Grant{grant("flow:project:read", "project", "a"), grant("flow:project:read", "project", "b")},
			[]Rule{{Project: "a", Capabilities: []string{"project:read"}}, {ID: "r-3", Project: "b", Capabilities: []string{"project:read"}}}},
		{"two workflows", []*policyv1.Grant{grant("flow:work_item:read", "project", "a", "instance", ins1), grant("flow:work_item:read", "project", "a", "instance", ins2)},
			[]Rule{{Project: "a", Instances: []string{ins1, ins2}, Capabilities: []string{"work_item:read"}}}},
		{"every workflow", []*policyv1.Grant{grant("flow:work_item:read", "project", "a", "instance", "*")},
			[]Rule{{Project: "a", Capabilities: []string{"work_item:read"}}}},
	} {
		pr := proposeShared(&Policy{}, &policyv1.Policy{Rules: []*policyv1.Rule{
			{Id: "r", Principals: []string{"u"}, Grants: c.grants},
			{Id: "r-2", Principals: []string{"v"}, Grants: []*policyv1.Grant{grant("*")}},
		}})
		if hasErrors(pr.issues) {
			t.Errorf("%s: %v", c.name, pr.issues)
			continue
		}
		got := pr.policy.Flow[:len(pr.policy.Flow)-1]
		if len(got) != len(c.want) {
			t.Errorf("%s: %+v", c.name, got)
			continue
		}
		for i, want := range c.want {
			if want.ID == "" {
				want.ID = "r"
			}
			if want.Principals = []string{"u"}; ruleKey(got[i]) != ruleKey(want) {
				t.Errorf("%s: rule %d = %s, want %s", c.name, i, ruleKey(got[i]), ruleKey(want))
			}
		}
		if err := pr.policy.ValidateForWrite(); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestStructuredDraftIssues(t *testing.T) {
	rule := func(g *policyv1.Grant) *policyv1.Policy {
		return &policyv1.Policy{Rules: []*policyv1.Rule{{Principals: []string{"u"}, Grants: []*policyv1.Grant{g}}}}
	}
	test := func(a *policyv1.AssertionTest) *policyv1.Policy {
		return &policyv1.Policy{Tests: []*policyv1.AssertionTest{a}}
	}
	for _, c := range []struct {
		name, code, path string
		warning          bool
		doc              *policyv1.Policy
	}{
		{"unknown", "unknown_permission", "rules[0].grants[0].permission", false, rule(grant("flow:item:fly"))},
		{"other service", "unknown_permission", "rules[0].grants[0].permission", false, rule(grant("combine:repo:read"))},
		{"pattern", "unknown_permission", "rules[0].grants[0].permission", false, rule(grant("*:*:read"))},
		{"scoped star", "privileged_scoped", "rules[0].grants[0].scope", false, rule(grant("*", "project", "a"))},
		{"star for own project", "privileged_scoped", "rules[0].grants[0].scope", false, rule(grant("*", "project", "self"))},
		{"scoped policy admin", "privileged_scoped", "rules[0].grants[0].scope", false, rule(grant("flow:policy:super_admin", "project", "a"))},
		{"undeclared key", "unknown_scope_key", "rules[0].grants[0].scope", false, rule(grant("flow:project:read", "repo", "a"))},
		{"workflow", "unknown_scope_key", "rules[0].grants[0].scope", false, rule(grant("flow:project:read", "instance", "board"))},
		{"privileged workflow", "unknown_scope_key", "rules[0].grants[0].scope", false, rule(grant("flow:audit:read", "instance", "*"))},
		{"useless project", "unknown_scope_key", "rules[0].grants[0].scope", true, rule(grant("flow:template:read", "project", "a"))},
		{"project pattern", "invalid_pattern", "rules[0].grants[0].scope", false, rule(grant("flow:project:read", "project", "[a"))},
		{"empty project", "invalid_pattern", "rules[0].grants[0].scope", false, rule(grant("flow:project:read", "project", ""))},
		{"workflow pattern", "invalid_pattern", "rules[0].grants[0].scope", false, rule(grant("flow:work_item:read", "instance", "a*"))},
		{"alias", "alias", "rules[0].grants[0].permission", true, rule(grant("project:read"))},
		{"no principals", "empty_principals", "rules[0].principals", false, &policyv1.Policy{Rules: []*policyv1.Rule{{Grants: []*policyv1.Grant{grant("*")}}}}},
		{"no grants", "empty_grants", "rules[0].grants", false, &policyv1.Policy{Rules: []*policyv1.Rule{{Principals: []string{"u"}}}}},
		{"group twice", "duplicate_group", "groups[1].name", false, &policyv1.Policy{Groups: []*policyv1.Group{{Name: "a"}, {Name: "a"}}}},
		{"member", "empty_principals", "groups[0].members[0]", false, &policyv1.Policy{Groups: []*policyv1.Group{{Name: "z", Members: []string{""}}}}},
		{"member pattern", "invalid_pattern", "groups[0].members[0]", false, &policyv1.Policy{Groups: []*policyv1.Group{{Name: "z", Members: []string{"a*"}}}}},
		{"bundle", "unknown_bundle", "bundle_assignments[0].bundle", false, &policyv1.Policy{BundleAssignments: []*policyv1.BundleAssignment{{Bundle: "reader", Principals: []string{"u"}}}}},
		{"test principal", "invalid_principal", "tests[0].principal", false, test(&policyv1.AssertionTest{Principal: "group:a", Allow: []string{"flow:project:read"}})},
		{"test permission", "unknown_permission", "tests[0].deny[0]", false, test(&policyv1.AssertionTest{Principal: "a", Deny: []string{"*"}})},
		{"test resource", "unknown_scope_key", "tests[0].resource", false, test(&policyv1.AssertionTest{Principal: "a", Resource: map[string]string{"repo": "x"}, Deny: []string{"flow:project:read"}})},
		{"empty test", "invalid_test", "tests[0]", false, test(&policyv1.AssertionTest{Principal: "a"})},
	} {
		pr := proposeShared(&Policy{}, c.doc)
		if hasErrors(pr.issues) == c.warning || len(pr.issues) != 1 {
			t.Errorf("%s: issues %v", c.name, pr.issues)
			continue
		}
		if i := pr.issues[0]; i.GetCode() != c.code || i.GetPath() != c.path || i.GetMessage() == "" {
			t.Errorf("%s: issue = %v", c.name, i)
		}
	}
}

func TestSourceDraftIssues(t *testing.T) {
	for _, c := range []struct{ source, code, path string }{
		{"{\n  \"groups\": x}", "invalid_document", ""},
		{`{"flow": [{"project": "*", "principals": ["a"], "capabilities": ["fly"]}]}`, "unknown_permission", "rules[0]"},
		{`{"flow": [{"project": "*", "principals": [], "capabilities": ["*"]}]}`, "empty_principals", "rules[0]"},
		{`{"flow": [{"project": "[", "principals": ["a"], "capabilities": ["*"]}]}`, "invalid_pattern", "rules[0]"},
		{`{"tests": [{"principal": "a", "expect": "allow"}]}`, "invalid_test", "tests"},
	} {
		pr := proposeSource(c.source)
		if len(pr.issues) != 1 || pr.issues[0].GetCode() != c.code || pr.issues[0].GetPath() != c.path {
			t.Errorf("%s: %v", c.source, pr.issues)
		}
	}
	if i := proposeSource("{\n  \"groups\": x}").issues[0]; i.GetLine() != 2 || i.GetColumn() == 0 {
		t.Errorf("syntax error has no place: %v", i)
	}
}

// A HuJSON document only gets what Flow must add, and keeps everything else.
func TestPinSource(t *testing.T) {
	const source = `// header
{
	"flow": [ // rules
		{ // first
			"project": "a", "principals": ["u"], "capabilities": ["work_item:read"],
			"instances": ["board", /* same */ "ins_11111111"],
		},
		{"project": "*", "principals": ["v"], "capabilities": ["*"]},
	],
	"groups": {"g": ["z", "b"]},
	// end
}`
	p, err := Parse([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	p.normalize()
	p.Flow[0].Instances = []string{"ins_11111111"}
	resolve := func(ref string) (string, error) { return strings.Replace(ref, "board", "ins_11111111", 1), nil }
	out, err := pinSource([]byte(source), p, resolve)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer(
		"{ // first", `{"id": "`+p.Flow[0].ID+`", // first`,
		`"board"`, `"ins_11111111"`,
		`{"project": "*"`, `{"id": "`+p.Flow[1].ID+`", "project": "*"`,
	).Replace(source)
	if string(out) != want {
		t.Errorf("source = %s\nwant %s", out, want)
	}
	if again, err := pinSource(out, p, resolve); err != nil || string(again) != want {
		t.Errorf("not stable (%v): %s", err, again)
	}
}

// The older routes skip tests that Flow cannot read, but say so.
func TestUnreadableTestsAreWarnings(t *testing.T) {
	p, err := Parse([]byte(`{"tests": [{"principal": "a", "allow": ["combine:repo:read"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	m := &Manager{}
	if w, err := m.Warnings(t.Context(), p); err != nil || len(w) != 1 || !strings.Contains(w[0], "combine:repo:read") {
		t.Errorf("warnings = %q, %v", w, err)
	}
	if res, err := m.runTests(t.Context(), p); err != nil || len(res) != 0 {
		t.Errorf("results = %v, %v", res, err)
	}
}
