// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func principalPolicy(principal string, caps ...string) *Policy {
	return &Policy{Flow: []Rule{{ID: "r", Project: "*", Principals: []string{principal}, Capabilities: caps}}}
}

func TestPrefixPrincipalMatching(t *testing.T) {
	for _, c := range []struct {
		entry, subject, username string
		want                     bool
	}{
		{"local-worker-*", "local-worker-wi-1", "local-worker-wi-1", true},
		{"local-worker-*", "local-worker-", "", true},
		{"local-worker-*", "local-worker", "", false},
		{"local-worker-*", "x-local-worker-1", "", false},
		// Anyone may pick this username; it must not grant worker rights.
		{"local-worker-*", "6f1c-uuid", "local-worker-x", false},
		{"local-worker-*", "", "local-worker-x", false},
		{"*", "anyone", "", true},
		{"alice", "sub-1", "alice", true},
		// Uses of "*" without a meaning match nobody, not even literally.
		{"a*b", "a*b", "a*b", false},
		{"a**", "a*", "a*", false},
		{"*a", "a", "a", false},
		{"group:*", "group:*", "x", false},
		{"group:team*", "team1", "team1", false},
	} {
		p := principalPolicy(c.entry, "work_item:read")
		if got := p.Can(c.subject, c.username, []string{"team1"}, "work_item:read", ProjectRef{Name: "flow"}, ProjectRef{}); got != c.want {
			t.Errorf("%q for subject %q, username %q = %v, want %v", c.entry, c.subject, c.username, got, c.want)
		}
	}
}

func TestGlobsRejectedOnWriteOnly(t *testing.T) {
	for entry, ok := range map[string]bool{
		"*": true, "a*": true, "local-worker-*": true, "alice": true, "group:team": true,
		"*a": false, "a*b": false, "a**": false, "**": false, "a*b*": false,
		"group:*": false, "group:team-*": false, " *": false, "a* ": false,
	} {
		p := principalPolicy(entry, "work_item:read")
		if err := p.Validate(); err != nil {
			t.Errorf("%q must still load: %v", entry, err)
		}
		if err := p.ValidateForWrite(); (err == nil) != ok {
			t.Errorf("write %q: %v, want ok=%v", entry, err, ok)
		}
	}
	p := &Policy{Groups: map[string][]string{"team": {"local-worker-*"}}}
	if p.Validate() != nil || p.ValidateForWrite() == nil {
		t.Error("a glob group member must load but not be written")
	}
}

func TestDelegatedPrefixLimits(t *testing.T) {
	// "ops-*" holds policy:operate, so every ops-… principal is protected.
	base := func() *Policy {
		p := delegationBase()
		p.Flow = append(p.Flow,
			Rule{ID: "r-prefix", Project: "*", Principals: []string{"ops-*"}, Capabilities: []string{CapPolicyOperate}},
			Rule{ID: "r-workers", Project: "*", Principals: []string{"local-worker-*"}, Capabilities: []string{"work_item:read"}})
		return p
	}
	join := func(group, member string) func(*Policy) {
		return func(p *Policy) { p.Groups[group] = append(p.Groups[group], member) }
	}
	for name, c := range map[string]struct {
		edit func(*Policy)
		ok   bool
	}{
		"prefix over bootstrap admin":   {addRule("kaz*", "work_item:read"), false},
		"prefix over admin member":      {addRule("al*", "work_item:read"), false},
		"prefix over super principal":   {addRule("root-*", "work_item:read"), false},
		"prefix inside protected one":   {addRule("ops-a*", "work_item:read"), false},
		"prefix around protected one":   {addRule("op*", "work_item:read"), false},
		"name inside protected prefix":  {addRule("ops-new", "work_item:read"), false},
		"move name in protected prefix": {join("team-leads-neon", "ops-new"), false},
		"prefix gets bot:manage":        {addRule("local-worker-*", "bot:manage"), false},
		"prefix gets forge:merge":       {addRule("svc-*", "forge:merge"), false},
		"prefix gets policy:read":       {addRule("svc-*", CapPolicyRead), false},
		"prefix gets star":              {addRule("svc-*", "*"), false},
		"harmless prefix":               {addRule("svc-*", "work_item:read"), true},
		"widen worker prefix":           {addRule("local-worker-*", "work_item:write"), true},
		"unrelated member":              {join("team-leads-neon", "opsy"), true},
	} {
		after := base()
		c.edit(after)
		err := ValidateDelegatedChange(base(), after, testBootstrap, Caller{})
		if c.ok && err != nil || !c.ok && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: err = %v, want ok=%v", name, err, c.ok)
		}
	}
	for name, want := range map[string]bool{"ops-new": true, "ops-*": true, "ops-a*b*": true, "alice": true, "local-worker-1": false, "opsy": false} {
		if got := IsProtectedPrincipal(base(), testBootstrap, name); got != want {
			t.Errorf("IsProtectedPrincipal(%q) = %v, want %v", name, got, want)
		}
	}
}
