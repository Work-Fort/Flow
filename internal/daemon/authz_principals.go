// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"slices"

	"github.com/charmbracelet/log"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// visiblePrincipals returns the part of Hive's principal directory that the
// caller may see: all of it with agent:read on every project or as a super
// admin, else themselves and the members of the teams they are in now. Of the
// others' teams only the shared ones are shown. It does not change list, whose
// team slices Flow's own directory cache shares.
//
// list may be old, so it never decides who is in a team: Hive's team directory
// does, asked on each call. Without its answer the caller sees only themselves.
func (a *AuthzService) visiblePrincipals(ctx context.Context, list []domain.Principal) []domain.Principal {
	if a.seesAllPrincipals(ctx) {
		return list
	}
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok {
		return nil
	}
	self, ok := a.directoryEntry(id, list)
	if !ok {
		return nil
	}
	teams := a.currentTeams(ctx, id, self)
	var out []domain.Principal
	for _, p := range list {
		var slugs []string
		primary := ""
		for _, t := range teams {
			if !isMember(t, p) {
				continue
			}
			slugs = append(slugs, t.Slug)
			if t.ID != "" && t.ID == p.TeamID {
				primary = t.ID
			}
		}
		if len(slugs) == 0 && !samePrincipal(p, self) {
			continue
		}
		slices.Sort(slugs)
		p.Teams, p.TeamID = slugs, primary
		out = append(out, p)
	}
	return out
}

// seesAllPrincipals reports whether the caller may read agents everywhere, not
// just on some projects. The empty target matches only rules for "*".
func (a *AuthzService) seesAllPrincipals(ctx context.Context) bool {
	return a.Authorize(ctx, "agent:read", policy.ProjectRef{}) == nil ||
		a.Authorize(ctx, policy.CapPolicySuperAdmin, policy.ProjectRef{}) == nil
}

// directoryEntry returns the caller's own entry of list. A person's sign-in and
// any external caller are found only by subject. Other credentials may carry a
// username instead; one that fits several entries finds none.
func (a *AuthzService) directoryEntry(id flowauth.Identity, list []domain.Principal) (domain.Principal, bool) {
	kind, username := principalKind(id), a.policyUsername(id)
	bySubject := id.External || kind == "user"
	var found []domain.Principal
	for _, p := range list {
		if kind != "" && p.Kind != kind {
			continue
		}
		if p.Principal == id.Subject && id.Subject != "" {
			if kind != "" {
				return p, true
			}
			found = append(found, p)
			continue
		}
		if !bySubject && (p.Username != "" && (p.Username == id.Subject || p.Username == username) || p.Principal == username) {
			found = append(found, p)
		}
	}
	if len(found) != 1 {
		return domain.Principal{}, false
	}
	return found[0], true
}

// currentTeams returns the teams that self, the caller id, is in now. A caller
// of an additional issuer is in no team.
func (a *AuthzService) currentTeams(ctx context.Context, id flowauth.Identity, self domain.Principal) []domain.DirectoryTeam {
	if id.External || a.teams == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, teamsTimeout)
	defer cancel()
	teams, err := a.teams.ListTeams(ctx)
	if err != nil {
		log.Warn("principals: hive's teams can't be read, so the caller sees only themselves", "err", err)
		return nil
	}
	var out []domain.DirectoryTeam
	for _, t := range teams {
		if isMember(t, self) {
			out = append(out, t)
		}
	}
	return out
}

func isMember(t domain.DirectoryTeam, p domain.Principal) bool {
	return slices.ContainsFunc(t.Members, func(m domain.DirectoryMember) bool {
		return m.Principal == p.Principal && m.Kind == p.Kind
	})
}

func samePrincipal(a, b domain.Principal) bool { return a.Kind == b.Kind && a.Principal == b.Principal }
