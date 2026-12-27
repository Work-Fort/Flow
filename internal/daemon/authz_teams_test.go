// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"errors"
	"testing"
	"time"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

func TestAuthorizeByTeam(t *testing.T) {
	ann := flowauth.Identity{Subject: "sub-1", Username: "ann"}
	external := ann
	external.External = true
	ops := domain.DirectoryTeam{ID: "team-1", Slug: "ops", Members: []domain.DirectoryMember{{Kind: "user", Principal: "sub-1", Username: "ann"}}}
	dir := &teamList{teams: []domain.DirectoryTeam{ops}}
	pol := staticPolicy{&policy.Policy{Flow: []policy.Rule{{Project: "*", Principals: []string{"team:ops"}, Capabilities: []string{policy.CapWorkItemRead}}}}}
	a := NewAuthzService(nil, pol).WithTeamDirectory(dir)
	may := func(id flowauth.Identity) bool {
		return a.Authorize(flowauth.ContextWithIdentity(t.Context(), id), policy.CapWorkItemRead, policy.ProjectRef{}) == nil
	}
	expire := func() { a.policyTeams.until = time.Time{} }

	if !may(ann) || may(external) || may(flowauth.Identity{Subject: "sub-2", Groups: []string{"team:ops", "ops"}}) {
		t.Error("only the member of the main issuer is in the team")
	}
	// An older answer is not used once Hive fails.
	expire()
	dir.err = errors.New("down")
	if may(ann) {
		t.Error("allowed while hive is down")
	}
	if err := a.GuardKeyIdentity(flowauth.ContextWithIdentity(t.Context(), flowauth.Identity{Subject: "x"}), "new", policy.ProjectRef{}, nil); err == nil {
		t.Error("a key was allowed while the teams are unknown")
	}
	expire()
	dir.err = nil
	if !may(ann) {
		t.Error("refused after hive is back")
	}
	expire()
	dir.teams = []domain.DirectoryTeam{ops, {ID: "team-2", Slug: "ops"}}
	if may(ann) {
		t.Error("an ambiguous slug gave a right")
	}
	expire()
	dir.teams = nil
	if may(ann) {
		t.Error("a removed member kept the right")
	}
}

// A caller gets nothing from a team member of the other kind with their name.
func TestTeamRulesKeepTheKind(t *testing.T) {
	dir := &teamList{teams: []domain.DirectoryTeam{{ID: "team-1", Slug: "ops", Members: []domain.DirectoryMember{
		{Kind: "user", Principal: "sub-1", Username: "ann"}, {Kind: "agent", Principal: "lead-1"}}}}}
	pol := staticPolicy{&policy.Policy{Flow: []policy.Rule{{Project: "*", Principals: []string{"team:ops"}, Capabilities: []string{policy.CapWorkItemRead}}}}}
	a := NewAuthzService(nil, pol).WithTeamDirectory(dir)
	for _, tc := range []struct {
		name string
		id   flowauth.Identity
		want bool
	}{
		{"person", flowauth.Identity{Subject: "sub-1", Username: "ann", AuthMethod: "oidc"}, true},
		{"person called like the agent", flowauth.Identity{Subject: "sub-2", Username: "lead-1", AuthMethod: "oidc"}, false},
		{"agent's certificate", flowauth.Identity{Subject: "lead-1", Username: "lead-1", AuthMethod: "mtls"}, true},
		{"agent's key", flowauth.Identity{Subject: "lead-1", Username: "lead-1", AuthMethod: "key", AgentKey: true}, true},
		{"agent called like the person", flowauth.Identity{Subject: "ann", Username: "ann", AuthMethod: "mtls"}, false},
	} {
		if got := a.Authorize(flowauth.ContextWithIdentity(t.Context(), tc.id), policy.CapWorkItemRead, policy.ProjectRef{}) == nil; got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
