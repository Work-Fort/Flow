// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

const (
	// teamsKept is how long the policy works with one answer of Hive's team
	// directory, and so how long a removed member can keep the team's rights.
	teamsKept = 15 * time.Second
	// teamsRetry is how long a failed read is not repeated.
	teamsRetry   = 3 * time.Second
	teamsTimeout = 5 * time.Second
)

// policyTeams are the members of Hive's teams, for "team:<slug>" principals.
type policyTeams struct {
	mu      sync.Mutex
	members map[string][]policy.TeamMember
	until   time.Time
}

// read returns the members by slug, or nil if Hive does not give them now. An
// older answer is never used instead.
func (t *policyTeams) read(ctx context.Context, dir domain.TeamDirectory) map[string][]policy.TeamMember {
	if dir == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Now().Before(t.until) {
		return t.members
	}
	// The answer is for every caller, not just the one who asked first.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teamsTimeout)
	defer cancel()
	list, err := dir.ListTeams(ctx)
	if err != nil {
		log.Warn("policy: hive's teams can't be read, so rules for teams match nobody", "err", err)
		t.members, t.until = nil, time.Now().Add(teamsRetry)
		return nil
	}
	members, seen := map[string][]policy.TeamMember{}, map[string]bool{}
	for _, team := range list {
		if team.Slug == "" {
			continue
		}
		if seen[team.Slug] {
			delete(members, team.Slug) // it is not clear which team a rule means
			continue
		}
		seen[team.Slug] = true
		for _, m := range team.Members {
			members[team.Slug] = append(members[team.Slug], policy.TeamMember{Kind: m.Kind, Principal: m.Principal, Username: m.Username})
		}
	}
	t.members, t.until = members, time.Now().Add(teamsKept)
	return members
}

// withTeams returns pol with the members of the teams that its rules name.
func (a *AuthzService) withTeams(ctx context.Context, pol *policy.Policy) *policy.Policy {
	if a == nil || !pol.NamesTeams() {
		return pol
	}
	return pol.WithTeams(a.policyTeams.read(ctx, a.teams))
}

// policyFor is withTeams for the requests of id. A caller of an additional
// issuer is in no team.
func (a *AuthzService) policyFor(ctx context.Context, pol *policy.Policy, id flowauth.Identity) *policy.Policy {
	if id.External {
		return pol
	}
	return a.withTeams(ctx, pol).ForKind(principalKind(id))
}

// principalKind is what id's credential proves about them: "user", "agent", or
// empty if it leaves that open, as an API key does that isn't made for an agent.
func principalKind(id flowauth.Identity) string {
	switch {
	case id.Agent, hasAgentCredential(id):
		return "agent"
	case id.AuthMethod == "oidc":
		return "user"
	}
	return ""
}
