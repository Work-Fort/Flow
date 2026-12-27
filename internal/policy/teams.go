// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"slices"
	"strings"
)

// TeamMember is a member of a Hive team: an agent, or a person of the main
// sign-in issuer.
type TeamMember struct {
	// Kind is "user" or "agent", or empty if Hive doesn't say.
	Kind      string
	Principal string
	Username  string
}

// ForKind returns p for a caller who is known to be a "user" or an "agent":
// being spelled like a team member of the other kind gives them nothing. With
// an empty kind it returns p. p itself does not change.
func (p *Policy) ForKind(kind string) *Policy {
	if p == nil || kind == "" {
		return p
	}
	out := *p
	out.callerKind = kind
	return &out
}

// NamesTeams reports whether a rule of p has a "team:<slug>" principal, so that
// p needs WithTeams.
func (p *Policy) NamesTeams() bool {
	return p != nil && slices.ContainsFunc(p.Flow, func(r Rule) bool { return slices.ContainsFunc(r.Principals, isTeam) })
}

// WithTeams returns p with the members of Hive's teams by slug. Without them a
// "team:<slug>" principal matches nobody. p itself does not change.
func (p *Policy) WithTeams(teams map[string][]TeamMember) *Policy {
	if p == nil {
		return nil
	}
	out := *p
	out.teams = teams
	return &out
}

// TeamsUnknown reports whether p names teams whose members it does not have.
func (p *Policy) TeamsUnknown() bool { return p.NamesTeams() && p.teams == nil }

// inTeam reports whether subject or username is a member of the team that
// entry, a "team:<slug>", names.
func (p *Policy) inTeam(entry, subject, username string) bool {
	if p == nil {
		return false
	}
	return slices.ContainsFunc(p.teams[strings.TrimPrefix(entry, teamPrefix)], func(m TeamMember) bool {
		if p.callerKind != "" && m.Kind != "" && m.Kind != p.callerKind {
			return false
		}
		return subject != "" && m.Principal == subject || username != "" && m.Username == username
	})
}
