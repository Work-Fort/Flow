// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

const groupPrefix = "group:"

// entryKind says how a rule's principal entry selects callers.
type entryKind int

const (
	entryExact   entryKind = iota // one subject or username
	entryGroup                    // "group:<name>"
	entryAny                      // "*"
	entryPrefix                   // "<prefix>*", subjects only
	entryInvalid                  // any other use of "*"; matches nobody
)

// classify returns the kind of a rule's principal entry and its name: the
// prefix without "*", the group name, or the entry itself.
func classify(entry string) (entryKind, string) {
	if entry == wildcardPrincipal {
		return entryAny, entry
	}
	group, isGroup := strings.CutPrefix(entry, groupPrefix)
	if !strings.Contains(entry, "*") {
		if isGroup {
			return entryGroup, group
		}
		return entryExact, entry
	}
	prefix, ok := strings.CutSuffix(entry, "*")
	if !ok || isGroup || strings.Contains(prefix, "*") || entry != strings.TrimSpace(entry) {
		return entryInvalid, entry
	}
	return entryPrefix, prefix
}

// globErrors describes every entry whose "*" has no meaning. Group members are
// always exact names.
func (p *Policy) globErrors() []error {
	var errs []error
	for _, g := range sortedKeys(p.Groups) {
		for i, m := range p.Groups[g] {
			if strings.Contains(m, "*") {
				errs = append(errs, problemf(codeInvalidPattern, "groups", "groups[%q][%d]: %q: group members cannot contain \"*\"", g, i, m))
			}
		}
	}
	for i, r := range p.Flow {
		for j, pr := range r.Principals {
			if kind, _ := classify(pr); kind == entryInvalid {
				errs = append(errs, problemf(codeInvalidPattern, fmt.Sprintf("rules[%d]", i), "flow[%d].principals[%d]: %q: \"*\" must stand alone or be the last character after a name prefix", i, j, pr))
			}
		}
	}
	return errs
}

// ValidateForWrite is Validate plus the checks that stored policies and policy
// files are exempt from, so that ones written by older versions still load.
func (p *Policy) ValidateForWrite() error {
	if err := p.Validate(); err != nil {
		return err
	}
	if errs := p.globErrors(); len(errs) > 0 {
		return errs[0]
	}
	if errs := p.targetErrors(); len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// agentCapabilities are what a rule for one persistent agent can give.
var agentCapabilities = []string{
	CapAgentControlRead, CapAgentControlHold, CapAgentControlRelease, CapAgentControlDelegateHold, CapAgentControlDelegateRelease,
}

// teamCapabilities are what a rule for one team can give.
var teamCapabilities = []string{CapProvisioningDelegateCreate, CapProvisioningDelegateCleanup}

// targetErrors describes every rule for one agent or team that is malformed or
// names a capability that such a target doesn't have, and every grant of a
// capability that delegates to someone or for something that can't have it.
func (p *Policy) targetErrors() []error {
	var errs []error
	for i, r := range p.Flow {
		at := fmt.Sprintf("rules[%d]", i)
		id, forAgent := targetsAgent(r.Project)
		if forAgent && !validTargetID(id) {
			errs = append(errs, problemf(codeInvalidPattern, at, "flow[%d]: %q must be %s<Hive agent ID>, without patterns", i, r.Project, AgentTargetPrefix))
			continue
		}
		team, forTeam := targetsTeam(r.Project)
		if forTeam && !validTargetID(team) {
			errs = append(errs, problemf(codeInvalidPattern, at, "flow[%d]: %q must be %s<Hive team ID>, without patterns", i, r.Project, TeamTargetPrefix))
			continue
		}
		for j, c := range r.Capabilities {
			switch {
			case forAgent && !slices.Contains(agentCapabilities, c):
				errs = append(errs, problemf(codeUnknownScopeKey, at, "flow[%d].capabilities[%d]: a rule for one agent cannot grant %q, only %s", i, j, c, strings.Join(agentCapabilities, ", ")))
			case forTeam && !slices.Contains(teamCapabilities, c):
				errs = append(errs, problemf(codeUnknownScopeKey, at, "flow[%d].capabilities[%d]: a rule for one team cannot grant %q, only %s", i, j, c, strings.Join(teamCapabilities, ", ")))
			case delegatesProvisioning(c) && !r.exactTarget(c):
				errs = append(errs, problemf(codeInvalidPattern, at, "flow[%d].capabilities[%d]: %s needs one exact team (%s<Hive team ID>), not project %q", i, j, c, TeamTargetPrefix, r.Project))
			case delegatesHolds(c) && !r.exactTarget(c):
				errs = append(errs, problemf(codeInvalidPattern, at, "flow[%d].capabilities[%d]: %s needs one exact project ID (%s...) or agent (%s<Hive agent ID>), not project %q", i, j, c, domain.ProjectIDPrefix, AgentTargetPrefix, r.Project))
			case delegates(c) && len(r.grantees(c)) < len(r.Principals):
				errs = append(errs, problemf(codeInvalidPattern, at, "flow[%d].capabilities[%d]: %s is only for services by their exact names, not for groups, teams or \"*\"", i, j, c))
			}
		}
	}
	return errs
}

// WildcardWarnings describes every rule that grants something to "*": to every
// caller who can sign in, outside testers included.
func (p *Policy) WildcardWarnings() []string {
	if p == nil {
		return nil
	}
	var out []string
	for i, r := range p.Flow {
		if !slices.ContainsFunc(r.Principals, func(pr string) bool { return strings.TrimSpace(pr) == wildcardPrincipal }) {
			continue
		}
		where := fmt.Sprintf("project %q", r.Project)
		if r.limited() {
			where += fmt.Sprintf(" (instances %s)", strings.Join(r.Instances, ", "))
		}
		out = append(out, fmt.Sprintf("%s grants %s on %s to \"*\": everyone who can sign in, including outside testers",
			ruleName(i, r), strings.Join(r.Capabilities, ", "), where))
	}
	return out
}

// ruleName names rule i of a policy in a message.
func ruleName(i int, r Rule) string {
	name := fmt.Sprintf("flow[%d]", i)
	if r.ID != "" {
		name += fmt.Sprintf(" (%s)", r.ID)
	}
	return name
}

// privilegedTeamGrant says what r gives to a team that a delegated admin could
// not, or "" if there is nothing. Whoever manages the team in Hive decides who
// gets it.
func privilegedTeamGrant(r Rule) string {
	var teams, caps []string
	for _, entry := range r.Principals {
		if isTeam(entry) {
			teams = append(teams, entry)
		}
	}
	for _, c := range r.Capabilities {
		if protectedCapability(c) {
			caps = append(caps, c)
		}
	}
	if len(teams) == 0 || len(caps) == 0 {
		return ""
	}
	return fmt.Sprintf("grants %s on project %q to %s: team leads choose the members of a team in Hive, so grant protected permissions to a policy group or to named principals instead",
		strings.Join(caps, ", "), r.Project, strings.Join(teams, ", "))
}

// PrivilegedTeamWarnings describes every rule that grants "*" or a privileged
// capability to a team.
func (p *Policy) PrivilegedTeamWarnings() []string {
	if p == nil {
		return nil
	}
	var out []string
	for i, r := range p.Flow {
		if w := privilegedTeamGrant(r); w != "" {
			out = append(out, ruleName(i, r)+" "+w)
		}
	}
	return out
}

func (p *Policy) logWildcards(source string) {
	for _, w := range p.WildcardWarnings() {
		log.Warn("policy rule grants to everyone", "source", source, "rule", w)
	}
}

// warnLoaded logs the entries of a loaded policy that match nobody, its rules
// that match everyone, and its rules that name a capability without effect.
func (p *Policy) warnLoaded(source string) {
	p.logWildcards(source)
	for _, err := range p.globErrors() {
		log.Warn("policy entry matches nobody", "source", source, "err", err)
	}
	for _, err := range p.targetErrors() {
		log.Warn("policy rule gives less than it says", "source", source, "err", err)
	}
	for i, r := range p.Flow {
		for _, c := range deprecatedCapabilities {
			if slices.Contains(r.Capabilities, c) {
				log.Warn("policy rule names a deprecated capability that gives nothing: remove it",
					"source", source, "rule", fmt.Sprintf("flow[%d]", i), "id", r.ID, "capability", c)
			}
		}
	}
}

// nameProtected reports whether a caller called name is, or is matched by, one
// of the protected principals.
func nameProtected(principals map[string]bool, name string) bool {
	if principals[name] || principals[wildcardPrincipal] {
		return true
	}
	for p := range principals {
		if kind, prefix := classify(p); kind == entryPrefix && strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// entryProtected reports whether a rule's principal entry can match one of the
// protected principals. Groups and "*" are judged separately.
func entryProtected(principals map[string]bool, entry string) bool {
	switch kind, prefix := classify(entry); kind {
	case entryExact:
		return nameProtected(principals, entry)
	case entryPrefix:
		if nameProtected(principals, prefix) {
			return true
		}
		for p := range principals {
			if kind, name := classify(p); (kind == entryExact || kind == entryPrefix) && strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	default:
		return principals[entry]
	}
}

// IsProtectedPrincipal reports whether name is, or is matched by, a protected
// principal (see ProtectedPrincipals).
func IsProtectedPrincipal(p *Policy, bootstrapAdmins []string, name string) bool {
	return nameProtected(ProtectedPrincipals(p, bootstrapAdmins), name)
}

// Names reports whether a group of p has name as a member, or a rule matches a
// caller with that name and these groups. Rules for everyone do not count.
func (p *Policy) Names(name string, groups []string) bool {
	if p == nil || name == "" {
		return false
	}
	for _, members := range p.Groups {
		if slices.Contains(members, name) {
			return true
		}
	}
	set := map[string]struct{}{}
	for _, g := range groups {
		set[strings.TrimSpace(g)] = struct{}{}
	}
	return slices.ContainsFunc(p.Flow, func(r Rule) bool {
		return slices.ContainsFunc(r.Principals, func(entry string) bool {
			return entry != wildcardPrincipal && p.matchesEntry(entry, name, name, set)
		})
	})
}
