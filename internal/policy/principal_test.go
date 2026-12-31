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

func TestProtectedPrefix(t *testing.T) {
	// "root-*" is a super admin, so every root-... principal is protected. An
	// admin's prefix protects nobody.
	base := func() *Policy {
		p := delegationBase()
		p.Flow = append(p.Flow,
			Rule{ID: "r-prefix", Project: "*", Principals: []string{"root-*"}, Capabilities: []string{CapPolicySuperAdmin}},
			Rule{ID: "r-ops-prefix", Project: "*", Principals: []string{"ops-*"}, Capabilities: []string{CapPolicyOperate}})
		return p
	}
	for name, c := range map[string]struct {
		principal, capability string
		ok                    bool
	}{
		"ordinary grant around it": {"roo*", "work_item:read", true},
		"bot:manage for a prefix":  {"local-worker-*", "bot:manage", true},
		"operate for a prefix":     {"svc-*", CapPolicyOperate, true},
		"star for a prefix":        {"svc-*", "*", false},
		"super for a prefix":       {"svc-*", CapPolicySuperAdmin, false},
	} {
		after := base()
		addRule(c.principal, c.capability)(after)
		err := ValidateDelegatedChange(base(), after)
		if c.ok && err != nil || !c.ok && !errors.Is(err, domain.ErrPermissionDenied) {
			t.Errorf("%s: err = %v, want ok=%v", name, err, c.ok)
		}
	}
	for name, want := range map[string]bool{
		"root-new": true, "root-*": true, "alice": true, "Alice": true, "kazw": true, "sam": true, "ops-new": false, "ops-bot": false, "bob": false, "rooty": false,
	} {
		if got := IsProtectedPrincipal(base(), testBootstrap, name); got != want {
			t.Errorf("IsProtectedPrincipal(%q) = %v, want %v", name, got, want)
		}
	}
}
