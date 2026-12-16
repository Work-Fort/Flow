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
		},
		Flow: []Rule{
			{ID: "r-admin", Project: "*", Principals: []string{"group:admin"}, Capabilities: []string{"*"}},
			{ID: "r-ops", Project: "*", Principals: []string{"group:agent-operations"}, Capabilities: []string{CapPolicyOperate}},
			{ID: "r-super", Project: "*", Principals: []string{"group:superusers", "root-user"}, Capabilities: []string{CapPolicySuperAdmin}},
			{ID: "r-alice", Project: "flow", Principals: []string{"alice"}, Capabilities: []string{"work_item:read"}},
			{ID: "r-leads", Project: "flow", Principals: []string{"group:team-leads-neon"}, Capabilities: []string{"work_item:read"}},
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
		"add member to admin":      func(p *Policy) { p.Groups["admin"] = append(p.Groups["admin"], "eve") },
		"remove admin member":      func(p *Policy) { p.Groups["admin"] = nil },
		"delete admin group":       func(p *Policy) { delete(p.Groups, "admin") },
		"self into super group":    func(p *Policy) { p.Groups["superusers"] = append(p.Groups["superusers"], "ops-bot") },
		"add operator":             func(p *Policy) { p.Groups["agent-operations"] = append(p.Groups["agent-operations"], "eve") },
		"bootstrap into group":     func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "kazw") },
		"bootstrap into new":       func(p *Policy) { p.Groups["fresh"] = []string{"kazw"} },
		"super principal moved":    func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "root-user") },
		"admin member moved":       func(p *Policy) { p.Groups["team-leads-neon"] = append(p.Groups["team-leads-neon"], "alice") },
		"grant star":               addRule("eve", "*"),
		"grant super_admin":        addRule("eve", CapPolicySuperAdmin),
		"grant operate":            addRule("eve", CapPolicyOperate),
		"grant to admin group":     addRule("group:admin", "work_item:read"),
		"grant to bootstrap":       addRule("kazw", "work_item:read"),
		"wildcard bot:manage":      addRule("*", "bot:manage"),
		"wildcard provider:manage": addRule("*", CapProviderManage),
		"wildcard policy:read":     addRule("*", CapPolicyRead),
		"wildcard forge:merge":     addRule("*", "forge:merge"),
		"delete admin rule":        func(p *Policy) { p.Flow = slices.Delete(p.Flow, 0, 1) },
		"delete operator rule":     func(p *Policy) { p.Flow = slices.Delete(p.Flow, 1, 2) },
		"delete protected named":   func(p *Policy) { i := rule(p, "r-alice"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"narrow super rule":        func(p *Policy) { p.Flow[rule(p, "r-super")].Principals = []string{"root-user"} },
		"edit admin rule":          func(p *Policy) { p.Flow[0].Project = "flow" },
		"escalate normal rule":     func(p *Policy) { p.Flow[rule(p, "r-leads")].Capabilities = []string{"*"} },
		"retarget normal rule":     func(p *Policy) { p.Flow[rule(p, "r-leads")].Principals = []string{"group:superusers"} },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			err := ValidateDelegatedChange(delegationBase(), edit(fn), testBootstrap)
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
		"wildcard read":       addRule("*", "project:read"),
		"edit normal rule":    func(p *Policy) { p.Flow[rule(p, "r-leads")].Capabilities = []string{"work_item:write"} },
		"delete normal rule":  func(p *Policy) { i := rule(p, "r-leads"); p.Flow = slices.Delete(p.Flow, i, i+1) },
		"delete normal group": func(p *Policy) { delete(p.Groups, "team-leads-neon") },
	}
	for name, fn := range cases {
		t.Run(name, func(t *testing.T) {
			if err := ValidateDelegatedChange(delegationBase(), edit(fn), testBootstrap); err != nil {
				t.Fatalf("err = %v, want nil", err)
			}
		})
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
