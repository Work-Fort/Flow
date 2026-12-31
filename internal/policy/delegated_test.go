// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

var testBootstrap = []string{"kazw"}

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
		"add member to admin":          func(p *Policy) { p.Groups["admin"] = append(p.Groups["admin"], "eve") },
		"remove admin member":          func(p *Policy) { p.Groups["admin"] = nil },
		"delete admin group":           func(p *Policy) { delete(p.Groups, "admin") },
		"self into super group":        func(p *Policy) { p.Groups["superusers"] = append(p.Groups["superusers"], "ops-bot") },
		"grant star":                   addRule("eve", "*"),
		"grant star to everyone":       addRule("*", "*"),
		"grant star to a team":         addRule("team:flow", "*"),
		"grant super_admin":            addRule("eve", CapPolicySuperAdmin),
		"grant super_admin and others": addRule("eve", "project:read", CapPolicySuperAdmin),
		"grant super_admin on a project": func(p *Policy) {
			p.Flow = append(p.Flow, Rule{Project: "flow", Principals: []string{"eve"}, Capabilities: []string{CapPolicySuperAdmin}})
		},
		"delete admin rule":    func(p *Policy) { p.Flow = slices.Delete(p.Flow, 0, 1) },
		"copy admin rule":      func(p *Policy) { p.Flow = append(p.Flow, p.Flow[0]) },
		"narrow super rule":    func(p *Policy) { p.Flow[rule(p, "r-super")].Principals = []string{"root-user"} },
		"widen super rule":     func(p *Policy) { i := rule(p, "r-super"); p.Flow[i].Principals = append(p.Flow[i].Principals, "eve") },
		"describe super rule":  func(p *Policy) { p.Flow[rule(p, "r-super")].Description = "x" },
		"edit admin rule":      func(p *Policy) { p.Flow[0].Project = "flow" },
		"demote admin rule":    func(p *Policy) { p.Flow[0].Capabilities = []string{CapPolicyOperate} },
		"escalate normal rule": func(p *Policy) { p.Flow[rule(p, "r-leads")].Capabilities = []string{CapPolicySuperAdmin} },
		"escalate operators":   func(p *Policy) { p.Flow[rule(p, "r-ops")].Capabilities = []string{"*"} },
		"empty policy":         func(p *Policy) { *p = Policy{} },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateDelegatedChange(delegationBase(), edit(fn))
			if !errors.Is(err, domain.ErrPermissionDenied) {
				t.Fatalf("err = %v, want ErrPermissionDenied", err)
			}
		})
	}
	if err := ValidateDelegatedChange(delegationBase(), nil); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("no policy: %v", err)
	}
}

func TestValidateDelegatedChangeAllows(t *testing.T) {
	cases := map[string]func(p *Policy){
		"no change":                  func(*Policy) {},
		"reorder rules":              func(p *Policy) { slices.Reverse(p.Flow) },
		"new rule IDs":               func(p *Policy) { p.Flow[0].ID, p.Flow[1].ID = "x", "y" },
		"reorder principals":         func(p *Policy) { slices.Reverse(p.Flow[rule(p, "r-super")].Principals) },
		"onboard agent":              func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "agent-new") },
		"offboard agent":             func(p *Policy) { p.Groups["team-leads-neon"] = nil },
		"new group":                  func(p *Policy) { p.Groups["team-new"] = []string{"agent-new"} },
		"delete normal group":        func(p *Policy) { delete(p.Groups, "team-leads-neon") },
		"delete normal rule":         func(p *Policy) { i := rule(p, "r-leads"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"add operator":               func(p *Policy) { p.Groups["agent-operations"] = append(p.Groups["agent-operations"], "eve") },
		"remove operators":           func(p *Policy) { p.Groups["agent-operations"] = nil },
		"delete operator rule":       func(p *Policy) { i := rule(p, "r-ops"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"grant to themselves":        addRule("ops-bot", "project:read"),
		"grant to admin group":       addRule("group:admin", "work_item:read"),
		"grant to bootstrap":         addRule("kazw", "work_item:read"),
		"rule of a super admin":      func(p *Policy) { i := rule(p, "r-alice"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"super admin in other group": func(p *Policy) { p.Groups["mixed"] = []string{"bob", "root-user", "kazw"} },
		"grant to everyone":          addRule("*", "bot:manage", "forge:merge"),
		"rule for everyone":          func(p *Policy) { i := rule(p, "r-all"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"grant to a team":            addRule("team:flow", CapPolicyOperate),
		"new holder in a group":      func(p *Policy) { p.Groups["onlookers"] = append(p.Groups["onlookers"], "eve") },
		"edit a privileged rule":     func(p *Policy) { p.Flow[rule(p, "r-merge")].Project = "*" },
		"star on one project": func(p *Policy) {
			p.Flow = append(p.Flow, Rule{Project: "flow", Principals: []string{"eve"}, Capabilities: []string{"*"}})
		},
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateDelegatedChange(delegationBase(), edit(fn)); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
		})
	}
}

// Of all capabilities only policy:super_admin is out of reach, to grant and to
// revoke.
func TestDelegatedCapabilities(t *testing.T) {
	for _, c := range sharedCapabilities {
		with := edit(addRule("eve", c.capability))
		for what, err := range map[string]error{
			"grant":  ValidateDelegatedChange(delegationBase(), with),
			"revoke": ValidateDelegatedChange(with, delegationBase()),
		} {
			if errors.Is(err, domain.ErrPermissionDenied) != (c.capability == CapPolicySuperAdmin) {
				t.Errorf("%s %s: %v", what, c.capability, err)
			}
		}
	}
}

// The group "admin" is like any other unless a rule makes it super admins.
func TestDelegatedAdminGroup(t *testing.T) {
	doc := func(capability string, members ...string) *Policy {
		return &Policy{Groups: map[string][]string{"admin": members}, Flow: []Rule{
			{ID: "r", Project: "*", Principals: []string{"group:admin"}, Capabilities: []string{capability}},
		}}
	}
	if err := ValidateDelegatedChange(doc(CapPolicyOperate, "kazw"), doc(CapPolicyOperate, "kazw", "eve")); err != nil {
		t.Errorf("group of admins: %v", err)
	}
	if err := ValidateDelegatedChange(doc("*", "kazw"), doc("*", "kazw", "eve")); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("group of super admins: %v", err)
	}
}

func TestProtectedGroupsAndRules(t *testing.T) {
	p := delegationBase()
	if got, want := sortedKeys(ProtectedGroups(p)), []string{"admin", "superusers"}; !slices.Equal(got, want) {
		t.Errorf("groups = %q, want %q", got, want)
	}
	for i, protected := range ProtectedRules(p) {
		if want := p.Flow[i].ID == "r-admin" || p.Flow[i].ID == "r-super"; protected != want {
			t.Errorf("rule %s protected = %v, want %v", p.Flow[i].ID, protected, want)
		}
	}
	if got, want := sortedKeys(ProtectedPrincipals(p, testBootstrap)), []string{"alice", "kazw", "root-user", "sam"}; !slices.Equal(got, want) {
		t.Errorf("principals = %q, want %q", got, want)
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
