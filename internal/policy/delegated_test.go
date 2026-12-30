// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

var testBootstrap = []string{"kazw"}

// testOperator is a delegated admin whose sign-in gives a group that the policy
// does not connect with admins.
var testOperator = Caller{Name: "ops-bot", Subject: "ops-sub", Username: "ops-bot", Groups: []string{"signed-in"}}

func delegationBase() *Policy {
	return &Policy{
		Groups: map[string][]string{
			"admin":            {"alice"},
			"agent-operations": {"ops-bot"},
			"team-leads-neon":  {"lead-1"},
			"superusers":       {"sam"},
			"mixed":            {"alice", "bob"},
			"onlookers":        {"olga"},
		},
		Flow: []Rule{
			{ID: "r-admin", Project: "*", Principals: []string{"group:admin"}, Capabilities: []string{"*"}},
			{ID: "r-ops", Project: "*", Principals: []string{"group:agent-operations"}, Capabilities: []string{CapPolicyOperate}},
			{ID: "r-super", Project: "*", Principals: []string{"group:superusers", "root-user"}, Capabilities: []string{CapPolicySuperAdmin}},
			{ID: "r-alice", Project: "flow", Principals: []string{"alice"}, Capabilities: []string{"work_item:read"}},
			{ID: "r-leads", Project: "flow", Principals: []string{"group:team-leads-neon"}, Capabilities: []string{"work_item:read"}},
			{ID: "r-mixed", Project: "flow", Principals: []string{"group:mixed"}, Capabilities: []string{"work_item:read"}},
			{ID: "r-all", Project: "flow", Principals: []string{"*"}, Capabilities: []string{"project:read"}},
			{ID: "r-merge", Project: "flow", Principals: []string{"group:onlookers"}, Capabilities: []string{"forge:merge"}},
		},
	}
}

func edit(fn func(p *Policy)) *Policy {
	p := delegationBase().Clone()
	fn(p)
	return p
}

func addRule(principal string, caps ...string) func(*Policy) {
	return func(p *Policy) {
		p.Flow = append(p.Flow, Rule{ID: "new", Project: "*", Principals: []string{principal}, Capabilities: caps})
	}
}

func rule(p *Policy, id string) int {
	return slices.IndexFunc(p.Flow, func(r Rule) bool { return r.ID == id })
}

func TestValidateDelegatedChangeRejects(t *testing.T) {
	cases := map[string]func(p *Policy){
		"add member to admin":            func(p *Policy) { p.Groups["admin"] = append(p.Groups["admin"], "eve") },
		"remove admin member":            func(p *Policy) { p.Groups["admin"] = nil },
		"delete admin group":             func(p *Policy) { delete(p.Groups, "admin") },
		"self into super group":          func(p *Policy) { p.Groups["superusers"] = append(p.Groups["superusers"], "ops-bot") },
		"add operator":                   func(p *Policy) { p.Groups["agent-operations"] = append(p.Groups["agent-operations"], "eve") },
		"bootstrap into group":           func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "kazw") },
		"bootstrap into new":             func(p *Policy) { p.Groups["fresh"] = []string{"kazw"} },
		"super principal moved":          func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "root-user") },
		"admin member moved":             func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "alice") },
		"grant star":                     addRule("eve", "*"),
		"grant super_admin":              addRule("eve", CapPolicySuperAdmin),
		"grant operate":                  addRule("eve", CapPolicyOperate),
		"grant to admin group":           addRule("group:admin", "work_item:read"),
		"grant to bootstrap":             addRule("kazw", "work_item:read"),
		"wildcard bot:manage":            addRule("*", "bot:manage"),
		"wildcard provider:manage":       addRule("*", CapProviderManage),
		"wildcard policy:read":           addRule("*", CapPolicyRead),
		"grant agent:wake":               addRule("eve", CapAgentWake),
		"wildcard forge:merge":           addRule("*", "forge:merge"),
		"delete admin rule":              func(p *Policy) { p.Flow = slices.Delete(p.Flow, 0, 1) },
		"delete operator rule":           func(p *Policy) { p.Flow = slices.Delete(p.Flow, 1, 2) },
		"delete protected named":         func(p *Policy) { i := rule(p, "r-alice"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"narrow super rule":              func(p *Policy) { p.Flow[rule(p, "r-super")].Principals = []string{"root-user"} },
		"edit admin rule":                func(p *Policy) { p.Flow[0].Project = "flow" },
		"escalate normal rule":           func(p *Policy) { p.Flow[rule(p, "r-leads")].Capabilities = []string{"*"} },
		"join a group with an admin":     func(p *Policy) { p.Groups["mixed"] = append(p.Groups["mixed"], "eve") },
		"leave a group with an admin":    func(p *Policy) { p.Groups["mixed"] = []string{"alice"} },
		"grant to a group with an admin": addRule("group:mixed", "project:read"),
		"edit its rule":                  func(p *Policy) { p.Flow[rule(p, "r-mixed")].Capabilities = []string{"work_item:write"} },
		"grant to everyone":              addRule("*", "project:read"),
		"delete rule for everyone":       func(p *Policy) { i := rule(p, "r-all"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"narrow rule for everyone":       func(p *Policy) { p.Flow[rule(p, "r-all")].Principals = []string{"eve"} },
		"widen rule to everyone":         func(p *Policy) { p.Flow[rule(p, "r-leads")].Principals = []string{"*"} },
		"grant to a team":                addRule("team:flow", "project:read"),
		"grant to themselves":            addRule("ops-bot", "project:read"),
		"grant to own subject":           addRule("ops-sub", "project:read"),
		"grant to own prefix":            addRule("ops-s*", "project:read"),
		"grant to own sign-in group":     addRule("group:signed-in", "project:read"),
		"create own sign-in group":       func(p *Policy) { p.Groups["signed-in"] = []string{"eve"} },
		"join a privileged group":        func(p *Policy) { p.Groups["onlookers"] = append(p.Groups["onlookers"], "eve") },
		"leave a privileged group":       func(p *Policy) { p.Groups["onlookers"] = nil },
		"edit a privileged rule":         func(p *Policy) { p.Flow[rule(p, "r-merge")].Description = "x" },
		"retarget normal rule":           func(p *Policy) { p.Flow[rule(p, "r-leads")].Principals = []string{"group:superusers"} },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateDelegatedChange(delegationBase(), edit(fn), testBootstrap, testOperator)
			if !errors.Is(err, domain.ErrPermissionDenied) {
				t.Fatalf("err = %v, want ErrPermissionDenied", err)
			}
		})
	}
}

func TestValidateDelegatedChangeAllows(t *testing.T) {
	cases := map[string]func(p *Policy){
		"no change":           func(*Policy) {},
		"reorder rules":       func(p *Policy) { slices.Reverse(p.Flow) },
		"onboard agent":       func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "agent-new") },
		"offboard agent":      func(p *Policy) { p.Groups["team-leads-neon"] = nil },
		"new group":           func(p *Policy) { p.Groups["team-new"] = []string{"agent-new"} },
		"project write rule":  addRule("group:team-leads-neon", "work_item:write"),
		"grant to a holder":   addRule("group:onlookers", "project:read"),
		"harmless prefix":     addRule("svc-*", "project:read"),
		"edit normal rule":    func(p *Policy) { p.Flow[rule(p, "r-leads")].Capabilities = []string{"work_item:write"} },
		"delete normal rule":  func(p *Policy) { i := rule(p, "r-leads"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"delete normal group": func(p *Policy) { delete(p.Groups, "team-leads-neon") },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateDelegatedChange(delegationBase(), edit(fn), testBootstrap, testOperator); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
		})
	}
}

// No privileged capability can be granted, by its shared name or any other.
func TestDelegatedPrivilegedCapabilities(t *testing.T) {
	for _, c := range sharedCapabilities {
		err := ValidateDelegatedChange(delegationBase(), edit(addRule("eve", c.capability)), testBootstrap, testOperator)
		if errors.Is(err, domain.ErrPermissionDenied) != c.privileged {
			t.Errorf("grant %s: %v, privileged = %v", c.capability, err, c.privileged)
		}
	}
	// A direct holder of policy:operate is an admin like any other.
	base := func() *Policy {
		return &Policy{Flow: []Rule{{ID: "r", Project: "*", Principals: []string{"dora"}, Capabilities: []string{CapPolicyOperate}}}}
	}
	after := base()
	addRule("dora", "project:read")(after)
	if err := ValidateDelegatedChange(base(), after, nil, testOperator); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("rule for another delegated admin: %v", err)
	}
}

func TestProtectedGroupsAndRules(t *testing.T) {
	p := delegationBase()
	want := []string{"admin", "agent-operations", "mixed", "onlookers", "superusers"}
	if got := sortedKeys(ProtectedGroups(p, testBootstrap)); !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	for i, protected := range ProtectedRules(p, testBootstrap) {
		if want := p.Flow[i].ID != "r-leads"; protected != want {
			t.Errorf("rule %s protected = %v, want %v", p.Flow[i].ID, protected, want)
		}
	}
}

func TestDelegatedPolicyTests(t *testing.T) {
	doc := func(tests string) *Policy {
		p, err := Parse([]byte(`{"flow": [], "tests": ` + tests + `}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	const a, b = `{"name": "a", "principal": "eve", "deny": ["flow:project:read"]}`, `{"name": "b", "principal": "eve", "deny": ["flow:audit:read"]}`
	for name, c := range map[string]struct {
		before, after string
		ok            bool
	}{
		"same":        {"[" + a + "]", "[" + a + "]", true},
		"add":         {"[" + a + "]", "[" + b + "," + a + "]", true},
		"add first":   {"[]", "[" + a + "]", true},
		"remove":      {"[" + a + "," + b + "]", "[" + a + "]", false},
		"remove all":  {"[" + a + "]", "[]", false},
		"remove copy": {"[" + a + "," + a + "]", "[" + a + "," + b + "]", false},
		"change":      {"[" + a + "]", strings.Replace("["+a+"]", "project:read", "project:write", 1), false},
		"rename":      {"[" + a + "]", strings.Replace("["+a+"]", `"a"`, `"c"`, 1), false},
	} {
		if err := sameOtherKeys(doc(c.before), doc(c.after)); (err == nil) != c.ok || err != nil && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: %v, want ok=%v", name, err, c.ok)
		}
	}
}

func TestPolicyCapabilityImplication(t *testing.T) {
	p := delegationBase()
	for _, c := range []struct {
		user, capability string
		want             bool
	}{
		{"ops-bot", CapPolicyRead, true},
		{"ops-bot", CapPolicyOperate, true},
		{"ops-bot", CapPolicySuperAdmin, false},
		{"root-user", CapPolicyOperate, true},
		{"alice", CapPolicySuperAdmin, true},
		{"lead-1", CapPolicyRead, false},
	} {
		if got := p.Can(c.user, c.user, nil, c.capability, ProjectRef{}, ProjectRef{}); got != c.want {
			t.Errorf("Can(%s, %s) = %v, want %v", c.user, c.capability, got, c.want)
		}
	}
}
