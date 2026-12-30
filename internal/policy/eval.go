// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// This file answers the eval questions of workfort.policy.v1 with the matching
// of Can (Rule.covers and matchesEntry), so that the answers agree with what
// Flow enforces.

const teamPrefix = "team:"

// Kinds of a grant source.
const (
	sourceRule       = "rule"
	sourceSuperAdmin = "super_admin"
	sourceBootstrap  = "bootstrap"
	// sourceNoPolicy stands for everything that is open while no policy is
	// active.
	sourceNoPolicy = "no_policy"
)

// Reasons for a denied decision.
const (
	deniedNoGrant     = "no_grant"
	deniedTeamUnknown = "team_membership_unknown"
	deniedNoPolicy    = "no_policy"
)

// needsPolicy are the capabilities that nobody has while no policy is active.
var needsPolicy = []string{CapWorkerTraceRead, CapUsageRead, CapWorkerLeaseRead, CapPeerIntake, CapAgentControlDelegateHold, CapAgentControlDelegateRelease, CapAgentControlDelegate, CapProvisioningDelegateCreate, CapProvisioningDelegateCleanup, CapProvisioningDelegate, CapPolicyOperate, CapPolicySuperAdmin,
	CapCeremonyRequest, CapCeremonyLink, CapCeremonyRead, CapCeremonyDeliver}

// ceremonyCapabilities are never given to bootstrap admins by themselves.
var ceremonyCapabilities = []string{CapCeremonyRequest, CapCeremonyLink, CapCeremonyRead, CapCeremonyDeliver}

// isTeam reports whether a principal entry names a Hive team.
func isTeam(entry string) bool { return strings.HasPrefix(entry, teamPrefix) }

// SharedPermission returns the capability that name, canonical or an alias,
// stands for, and its canonical name. ok is false if there is none.
func SharedPermission(name string) (capability, canonical string, ok bool) {
	c, _ := capabilityNamed(name)
	if c == "" {
		return "", "", false
	}
	return c, sharedName(c), true
}

// IsScopeKey reports whether a resource may have key.
func IsScopeKey(key string) bool { return key == scopeProject || key == scopeInstance }

// seenBy returns the part of r that checks of capability look at.
func (r ProjectRef) seenBy(capability string) ProjectRef {
	c := sharedByCapability[capability]
	if !c.byProject {
		return ProjectRef{}
	}
	if !c.byInstance {
		r.Instance = InstanceRef{}
	}
	return r
}

// ruleName returns what a source calls rule i.
func (p *Policy) ruleName(i int) string {
	if id := p.Flow[i].ID; id != "" {
		return id
	}
	return fmt.Sprintf("rules[%d]", i)
}

// hit is one grant of a rule that gives a capability on the asked resource.
type hit struct {
	principals []string
	rule       string
	grant      *policyv1.Grant
	// super is set if the grant makes its holders super admins.
	super bool
	// self is set if the grant is only for callers from the asked project, or
	// from any project if anywhere is asked.
	self bool
}

func (h hit) source(entry string) *policyv1.GrantSource {
	kind := sourceRule
	if h.super && entry == groupPrefix+AdminGroup {
		kind = sourceSuperAdmin
	}
	return &policyv1.GrantSource{Kind: kind, Rule: h.rule, MatchedPrincipal: entry, Grant: h.grant}
}

// EvalOptions are what an Evaluator needs besides the policy.
type EvalOptions struct {
	People *People
	// Bootstrap are the bootstrap admins.
	Bootstrap []string
	// ProjectOf returns the caller's own project, for "self" rules.
	ProjectOf func(Credential) ProjectRef
	// Target is the resource. With Anywhere it is ignored: any will do.
	Target   ProjectRef
	Anywhere bool
}

// Evaluator answers questions about one policy and one resource.
type Evaluator struct {
	EvalOptions
	policy *Policy
	// groups are the policy groups that list a name.
	groups map[string][]string
}

// NewEvaluator returns an Evaluator for p, or for a Flow without a policy if p
// is nil.
func NewEvaluator(p *Policy, opts EvalOptions) *Evaluator {
	e := &Evaluator{EvalOptions: opts, policy: p, groups: map[string][]string{}}
	if e.People == nil {
		e.People = &People{}
	}
	if p != nil {
		for _, g := range sortedKeys(p.Groups) {
			for _, m := range p.Groups[g] {
				e.groups[m] = append(e.groups[m], g)
			}
		}
	}
	return e
}

// hits returns every grant that gives capability on the resource.
func (e *Evaluator) hits(capability string) []hit {
	if e.policy == nil {
		return nil
	}
	target := e.Target.seenBy(capability)
	byProject := sharedByCapability[capability].byProject
	var out []hit
	for i, r := range e.policy.Flow {
		self := r.Project == "self"
		if e.Anywhere {
			if !r.gives(capability) || r.Project != "*" && !byProject {
				continue
			}
		} else if !r.covers(capability, target, target) { // whether a caller is from there is decided later
			continue
		}
		for _, c := range r.Capabilities {
			one := r
			one.Capabilities = []string{c}
			if !one.gives(capability) {
				continue
			}
			super := c == CapPolicySuperAdmin && r.Project == "*" || c == "*" && r.everyProject()
			for _, g := range one.grantsOf(capability, target.Instance, e.Anywhere) {
				out = append(out, hit{principals: r.grantees(capability), rule: e.policy.ruleName(i), grant: g, super: super, self: self})
			}
		}
	}
	return out
}

// grantsOf returns the grants, in the shared form, with which r gives
// capability on inst, or on any instance. r has one capability, which gives it.
func (r Rule) grantsOf(capability string, inst InstanceRef, anywhere bool) []*policyv1.Grant {
	grants := r.sharedGrants()
	if r.limited() {
		// One grant for each instance, in order.
		var out []*policyv1.Grant
		for i, ref := range r.Instances {
			one := Rule{Instances: []string{ref}}
			if anywhere || one.matchInstance(inst) {
				out = append(out, grants[i])
			}
		}
		return out
	}
	for _, g := range grants {
		if g.GetPermission() == sharedName(capability) {
			return []*policyv1.Grant{g}
		}
	}
	return grants[:1] // "*", or a capability that includes this one
}

// asked is a person prepared for matching.
type asked struct {
	*person
	groups   []map[string]struct{} // by credential
	projects []*ProjectRef         // by credential, once looked up
}

func (e *Evaluator) prepare(who *person) *asked {
	a := &asked{person: who, projects: make([]*ProjectRef, len(who.credentials))}
	for _, c := range who.credentials {
		// The groups that EffectiveGroups returns.
		set := map[string]struct{}{}
		for _, g := range c.Groups {
			if g = strings.TrimSpace(g); g != "" {
				set[g] = struct{}{}
			}
		}
		for _, name := range []string{c.Subject, c.Username} {
			if name == "" {
				continue
			}
			for _, g := range e.groups[name] {
				set[g] = struct{}{}
			}
		}
		a.groups = append(a.groups, set)
	}
	return a
}

// matches reports whether entry of h gives its grant to a.
func (e *Evaluator) matches(a *asked, h hit, entry string) bool {
	for i, c := range a.credentials {
		if isTeam(entry) && c.External || !e.policy.matchesEntry(entry, c.Subject, c.Username, a.groups[i]) {
			continue
		}
		if !h.self {
			return true
		}
		if e.ProjectOf == nil {
			continue
		}
		if a.projects[i] == nil {
			own := e.ProjectOf(c)
			a.projects[i] = &own
		}
		target := e.Target
		if e.Anywhere {
			target = *a.projects[i]
		}
		if target.Same(*a.projects[i]) {
			return true
		}
	}
	return false
}

// decide decides capability for a. own is set if a source is about a itself,
// not just about everyone.
func (e *Evaluator) decide(a *asked, capability string, hits []hit) (d *policyv1.EvalDecision, own bool) {
	d = &policyv1.EvalDecision{Principal: a.name, Permission: sharedName(capability), DeniedReason: deniedNoGrant}
	builtin := func(kind, matched string) {
		d.Sources = append(d.Sources, &policyv1.GrantSource{Kind: kind, MatchedPrincipal: matched, Grant: &policyv1.Grant{Permission: "*"}})
	}
	if e.policy == nil {
		if d.DeniedReason = deniedNoPolicy; !slices.Contains(needsPolicy, capability) {
			builtin(sourceNoPolicy, wildcardPrincipal)
		}
	} else if !mustBeNamed(capability) && !slices.Contains(ceremonyCapabilities, capability) { // only the policy gives the others
		for _, admin := range e.Bootstrap {
			if slices.ContainsFunc(a.credentials, func(c Credential) bool {
				return !c.External && IsBootstrapAdmin([]string{admin}, c.Subject, c.Username)
			}) {
				builtin(sourceBootstrap, admin)
				own = true
			}
		}
	}
	for _, h := range hits {
		for _, entry := range h.principals {
			if isTeam(entry) && e.policy.teams == nil {
				d.DeniedReason = deniedTeamUnknown
			} else if e.matches(a, h, entry) {
				d.Sources = append(d.Sources, h.source(entry))
				own = own || entry != wildcardPrincipal || h.self
			}
		}
	}
	if d.Allowed = len(d.Sources) > 0; d.Allowed {
		d.DeniedReason = ""
	}
	return d, own
}

// May decides whether the named principal may exercise capability.
func (e *Evaluator) May(name, capability string) *policyv1.EvalDecision {
	d, _ := e.decide(e.prepare(e.People.lookup(name)), capability, e.hits(capability))
	d.Principal = name
	return d
}

// Everything decides every capability for the named principal.
func (e *Evaluator) Everything(name string) []*policyv1.EvalDecision {
	a := e.prepare(e.People.lookup(name))
	out := make([]*policyv1.EvalDecision, 0, len(sharedCapabilities))
	for _, c := range sharedCapabilities {
		d, _ := e.decide(a, c.capability, e.hits(c.capability))
		d.Principal = name
		out = append(out, d)
	}
	return out
}

// WhoMay returns the decisions of all principals that may exercise capability
// and whose name contains query, ignoring case, by name.
//
// A grant to "*" is the principal "*": it does not list everyone. A prefix is
// listed as written, beside the known names that it matches, and a team as
// "team:<slug>".
func (e *Evaluator) WhoMay(capability, query string) []*policyv1.EvalDecision {
	query = strings.ToLower(query)
	wanted := func(name string) bool { return strings.Contains(strings.ToLower(name), query) }
	hits := e.hits(capability)

	var out []*policyv1.EvalDecision
	for _, who := range e.People.withNamed(e.policy, e.Bootstrap) {
		if !wanted(who.name) {
			continue
		}
		if d, own := e.decide(e.prepare(who), capability, hits); own || who.name == wildcardPrincipal && d.GetAllowed() {
			out = append(out, d)
		}
	}
	seen := map[string]bool{}
	for _, h := range hits {
		for _, entry := range h.principals {
			if isTeam(entry) && !seen[entry] && wanted(entry) {
				seen[entry] = true
				out = append(out, teamDecision(entry, capability, hits))
			}
		}
	}
	slices.SortFunc(out, func(a, b *policyv1.EvalDecision) int { return strings.Compare(a.GetPrincipal(), b.GetPrincipal()) })
	return out
}

// teamDecision is the decision for a team itself: what its members get.
func teamDecision(team, capability string, hits []hit) *policyv1.EvalDecision {
	d := &policyv1.EvalDecision{Principal: team, Allowed: true, Permission: sharedName(capability)}
	for _, h := range hits {
		for _, entry := range h.principals {
			if entry == team || entry == wildcardPrincipal && !h.self {
				d.Sources = append(d.Sources, h.source(entry))
			}
		}
	}
	return d
}

// ErrInvalidDraft is returned for a draft that cannot be evaluated.
var ErrInvalidDraft = errors.New("the draft is not valid")

// DraftPolicy returns the policy of an unsaved draft. Its rules without an ID
// keep none.
func (m *Manager) DraftPolicy(ctx context.Context, draft *policyv1.PolicyDraft) (*Policy, error) {
	before := m.Snapshot().Policy
	if before == nil {
		before = &Policy{}
	}
	before, err := m.ResolveInstances(ctx, before)
	if err != nil {
		return nil, err
	}
	pr, err := proposeDraft(before, draft)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDraft, err)
	}
	for _, issue := range pr.issues {
		if issue.GetSeverity() == severityError {
			return nil, fmt.Errorf("%w: %s", ErrInvalidDraft, issue.GetMessage())
		}
	}
	if err := pr.policy.ValidateForWrite(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDraft, err)
	}
	return m.ResolveInstances(ctx, pr.policy)
}

// EvalTarget returns what a resource, a map of scope keys to values, names. A
// project or instance that does not exist keeps the form it was given in.
func (m *Manager) EvalTarget(ctx context.Context, resource map[string]string) (ProjectRef, error) {
	target, err := m.testTarget(ctx, resource)
	if err != nil || target.Instance.ID == "" || resource[scopeProject] == "" {
		return target, err
	}
	inst, err := m.store.GetInstance(ctx, target.Instance.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return target, nil
	}
	if err != nil {
		return target, fmt.Errorf("look up instance %s: %w", target.Instance.ID, err)
	}
	if inst.ProjectID != target.ID {
		return target, fmt.Errorf("%w: workflow %q is not in project %q", domain.ErrValidation, resource[scopeInstance], resource[scopeProject])
	}
	return target, nil
}
