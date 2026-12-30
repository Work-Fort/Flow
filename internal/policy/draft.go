// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	severityError   = "error"
	severityWarning = "warning"

	codeUnknownPermission = "unknown_permission"
	codeUnknownScopeKey   = "unknown_scope_key"
	codePrivilegedScoped  = "privileged_scoped"
	codeInvalidPattern    = "invalid_pattern"
	codeEmptyPrincipals   = "empty_principals"
	codeUnknownBundle     = "unknown_bundle"
	codeAlias             = "alias"
	codeGlobalOnly        = "global_only"
	codeInvalidDocument   = "invalid_document"
)

// problem is a validation error that knows its place in the shared model.
type problem struct {
	code, path string
	err        error
}

func (p *problem) Error() string { return p.err.Error() }
func (p *problem) Unwrap() error { return p.err }

func problemf(code, path, format string, args ...any) error {
	return &problem{code: code, path: path, err: fmt.Errorf(format, args...)}
}

type issueList []*policyv1.ValidationIssue

func (l *issueList) add(severity, code, path, format string, args ...any) {
	*l = append(*l, &policyv1.ValidationIssue{Severity: severity, Code: code, Path: path, Message: fmt.Sprintf(format, args...)})
}

func (l *issueList) failf(code, path, format string, args ...any) {
	l.add(severityError, code, path, format, args...)
}

func (l *issueList) warnf(code, path, format string, args ...any) {
	l.add(severityWarning, code, path, format, args...)
}

func hasErrors(issues []*policyv1.ValidationIssue) bool {
	return slices.ContainsFunc(issues, func(i *policyv1.ValidationIssue) bool { return i.GetSeverity() == severityError })
}

var linePattern = regexp.MustCompile(`line (\d+), column (\d+)`)

// issueOf describes err, which Parse or ValidateForWrite returned.
func issueOf(err error) *policyv1.ValidationIssue {
	issue := &policyv1.ValidationIssue{Severity: severityError, Code: codeInvalidDocument, Message: err.Error()}
	var p *problem
	if errors.As(err, &p) {
		issue.Code, issue.Path = p.code, p.path
		return issue
	}
	if m := linePattern.FindStringSubmatch(err.Error()); m != nil {
		line, lineErr := strconv.ParseUint(m[1], 10, 32)
		column, columnErr := strconv.ParseUint(m[2], 10, 32)
		if lineErr == nil && columnErr == nil {
			l, c := uint32(line), uint32(column)
			issue.Line, issue.Column = &l, &c
		}
	}
	return issue
}

// proposal is a policy that a change wants to save.
type proposal struct {
	policy *Policy // nil if it cannot be read
	// whole is set if policy.source is the document to store. Otherwise the
	// stored document is edited, and only modeled keys change.
	whole   bool
	modeled []string
	issues  issueList
	// ruleAt maps the rules of policy to those of a structured draft.
	ruleAt []int
	// structured is set if comments that get lost are to be reported.
	structured     bool
	rolledBackFrom *int64
	// ready is set once policy is valid and in the form to store.
	ready bool
}

// proposeSource reads a HuJSON draft.
func proposeSource(source string) *proposal {
	pr := &proposal{whole: true}
	p, err := Parse([]byte(source))
	if err != nil {
		pr.issues = issueList{issueOf(err)}
		return pr
	}
	pr.policy, pr.issues = p, slices.Clone(p.testIssues)
	return pr
}

// capabilityNamed returns the capability with the shared or today's name, and
// whether it was today's. The capability is empty if there is none.
func capabilityNamed(name string) (capability string, alias bool) {
	if _, ok := sharedByCapability[name]; ok {
		return name, true
	}
	return capabilityBySharedName[name], false
}

var capabilityBySharedName = func() map[string]string {
	m := make(map[string]string, len(sharedCapabilities))
	for _, c := range sharedCapabilities {
		m[sharedName(c.capability)] = c.capability
	}
	return m
}()

// proposeShared reads a structured draft that replaces the groups, rules and
// tests of before.
func proposeShared(before *Policy, doc *policyv1.Policy) *proposal {
	next := &Policy{Groups: map[string][]string{}, Flow: []Rule{}}
	pr := &proposal{policy: next, modeled: modeledKeys, structured: true}
	issues := &pr.issues

	for i, g := range doc.GetGroups() {
		at := fmt.Sprintf("groups[%d]", i)
		name := g.GetName()
		if _, dup := next.Groups[name]; dup {
			issues.failf("duplicate_group", at+".name", "%s: duplicate group %q", at, name)
			continue
		}
		if name == "" || name != strings.TrimSpace(name) {
			issues.failf("invalid_group", at+".name", "%s: the name %q is empty or has spaces around it", at, name)
		}
		for j, m := range g.GetMembers() {
			if path := fmt.Sprintf("%s.members[%d]", at, j); m == "" || m != strings.TrimSpace(m) {
				issues.failf(codeEmptyPrincipals, path, "%s: the name %q is empty or has spaces around it", path, m)
			} else if strings.Contains(m, "*") {
				issues.failf(codeInvalidPattern, path, "%s: %q: group members cannot contain \"*\"", path, m)
			}
		}
		next.Groups[name] = append([]string{}, g.GetMembers()...)
	}
	for i := range doc.GetBundleAssignments() {
		at := fmt.Sprintf("bundle_assignments[%d]", i)
		issues.failf(codeUnknownBundle, at+".bundle", "%s: Flow does not support shared bundles yet", at)
	}

	used := map[string]bool{}
	for _, r := range doc.GetRules() {
		used[r.GetId()] = true
	}
	for i, r := range doc.GetRules() {
		for _, rule := range before.nativeRules(i, r, used, issues) {
			next.Flow = append(next.Flow, rule)
			pr.ruleAt = append(pr.ruleAt, i)
		}
	}

	for _, t := range doc.GetTests() {
		next.tests = append(next.tests, AssertionTest{
			Name: t.GetName(), Principal: t.GetPrincipal(), Resource: t.GetResource(), Allow: t.GetAllow(), Deny: t.GetDeny(),
		})
	}
	checkTests(next.tests, issues)
	return pr
}

// nativeRules returns rule i of a structured draft in the form that Flow
// stores: one rule, or one for each scope if its grants have several.
func (p *Policy) nativeRules(i int, r *policyv1.Rule, used map[string]bool, issues *issueList) []Rule {
	at := fmt.Sprintf("rules[%d]", i)
	if len(r.GetPrincipals()) == 0 {
		issues.failf(codeEmptyPrincipals, at+".principals", "%s: principals must not be empty", at)
	}
	for j, pr := range r.GetPrincipals() {
		path := fmt.Sprintf("%s.principals[%d]", at, j)
		if name := strings.TrimPrefix(pr, groupPrefix); name == "" || name != strings.TrimSpace(name) || pr != strings.TrimSpace(pr) {
			issues.failf(codeEmptyPrincipals, path, "%s: the name %q is empty or has spaces around it", path, pr)
		}
	}
	if len(r.GetGrants()) == 0 {
		issues.failf("empty_grants", at+".grants", "%s: a rule needs at least one grant", at)
		return nil
	}
	base := Rule{ID: r.GetId(), Description: r.GetDescription(), Principals: append([]string{}, r.GetPrincipals()...)}

	// Grants that did not change keep the form they are stored in: a "*" for one
	// project reads as many grants, but must stay "*".
	if old := p.sameGrants(i, r); old != nil {
		base.Project, base.Instances, base.Capabilities = old.Project, slices.Clone(old.Instances), slices.Clone(old.Capabilities)
		return []Rule{base}
	}

	var out []Rule
	for j, g := range r.GetGrants() {
		capability, project, instance, ok := readGrant(fmt.Sprintf("%s.grants[%d]", at, j), g, issues)
		if !ok {
			continue
		}
		var instances []string
		if instance != "" {
			instances = []string{instance}
		}
		k := slices.IndexFunc(out, func(o Rule) bool { return o.Project == project && slices.Equal(o.Instances, instances) })
		if k < 0 {
			rule := base
			rule.Project, rule.Instances = project, instances
			out = append(out, rule)
			k = len(out) - 1
		}
		if !slices.Contains(out[k].Capabilities, capability) {
			out[k].Capabilities = append(out[k].Capabilities, capability)
		}
	}
	// Instances of one project with the same capabilities share a rule.
	merged := out[:0]
	for _, rule := range out {
		k := slices.IndexFunc(merged, func(m Rule) bool {
			return m.limited() && rule.limited() && m.Project == rule.Project && slices.Equal(uniqueSorted(m.Capabilities), uniqueSorted(rule.Capabilities))
		})
		if k < 0 {
			merged = append(merged, rule)
		} else {
			merged[k].Instances = append(merged[k].Instances, rule.Instances...)
		}
	}
	if len(merged) > 1 {
		issues.warnf("rule_split", at+".grants", "%s: a Flow rule has one scope, so this one is saved as %d rules", at, len(merged))
		for k, n := 1, 2; k < len(merged) && base.ID != ""; n++ {
			if id := fmt.Sprintf("%s-%d", base.ID, n); !used[id] {
				used[id], merged[k].ID = true, id
				k++
			}
		}
	}
	return merged
}

// readGrant checks a grant of a structured draft. instance is empty if the
// grant covers all of them.
func readGrant(at string, g *policyv1.Grant, issues *issueList) (capability, project, instance string, ok bool) {
	project, instance = "*", ""
	scoped := false
	for _, key := range sortedKeys(g.GetScope()) {
		value := g.GetScope()[key]
		scoped = scoped || value != "*"
		switch key {
		case scopeProject:
			project = value
			if _, err := path.Match(value, "probe"); err != nil || value == "" || value != strings.TrimSpace(value) {
				issues.failf(codeInvalidPattern, at+".scope", "%s: %q is not a project name, pattern or ID", at, value)
				return "", "", "", false
			}
		case scopeInstance:
			if value == "*" {
				continue
			}
			instance = value
			if !domain.LooksLikeInstanceID(value) && domain.ValidateKey(value) != nil || value != strings.TrimSpace(value) {
				issues.failf(codeInvalidPattern, at+".scope", "%s: %q is neither a workflow ID (%s...) nor a workflow key", at, value, domain.InstanceIDPrefix)
				return "", "", "", false
			}
		default:
			issues.failf(codeUnknownScopeKey, at+".scope", "%s: Flow has no scope key %q", at, key)
			return "", "", "", false
		}
	}

	name := g.GetPermission()
	if name == "*" {
		if scoped {
			issues.failf(codePrivilegedScoped, at+".scope", "%s: \"*\" must not have a scope; name the permissions instead", at)
			return "", "", "", false
		}
		return "*", "*", "", true
	}
	capability, alias := capabilityNamed(name)
	if capability == "" {
		if strings.Contains(name, "*") {
			issues.failf(codeUnknownPermission, at+".permission", "%s: Flow does not support the pattern %q; name the permissions, or give \"*\" for all", at, name)
		} else {
			issues.failf(codeUnknownPermission, at+".permission", "%s: unknown permission %q", at, name)
		}
		return "", "", "", false
	}
	if alias {
		issues.warnf(codeAlias, at+".permission", "%s: %q is an older name of %q", at, name, sharedName(capability))
	}
	c := sharedByCapability[capability]
	_, hasProject := g.GetScope()[scopeProject]
	switch {
	case globalOnly(capability) && len(g.GetScope()) > 0:
		issues.failf(codeGlobalOnly, at+".scope", "%s: %s is for all of Flow and must not have a scope", at, sharedName(capability))
		return "", "", "", false
	case c.privileged && !c.byProject && len(g.GetScope()) > 0:
		issues.failf(codePrivilegedScoped, at+".scope", "%s: %s is privileged and must not have a scope", at, sharedName(capability))
		return "", "", "", false
	case instance != "" && !c.byInstance, c.privileged && g.GetScope()[scopeInstance] != "" && !c.byInstance:
		issues.failf(codeUnknownScopeKey, at+".scope", "%s: %s cannot be limited to one workflow", at, sharedName(capability))
		return "", "", "", false
	case hasProject && project != "*" && !c.byProject:
		issues.warnf(codeUnknownScopeKey, at+".scope", "%s: %s cannot be limited to a project, so this grant gives nothing", at, sharedName(capability))
	}
	return capability, project, instance, true
}

// sameGrants returns the rule of p that rule i of a structured draft comes from
// if its grants did not change.
func (p *Policy) sameGrants(i int, r *policyv1.Rule) *Rule {
	key := grantsKey(r.GetGrants())
	same := func(old *Rule) bool { return grantsKey(old.sharedGrants()) == key }
	if id := r.GetId(); id != "" {
		if j := slices.IndexFunc(p.Flow, func(o Rule) bool { return o.ID == id }); j >= 0 {
			if same(&p.Flow[j]) {
				return &p.Flow[j]
			}
			return nil
		}
	}
	if i < len(p.Flow) && same(&p.Flow[i]) {
		return &p.Flow[i]
	}
	for j := range p.Flow {
		if slices.Equal(p.Flow[j].Principals, r.GetPrincipals()) && same(&p.Flow[j]) {
			return &p.Flow[j]
		}
	}
	return nil
}

// grantsKey identifies a set of grants, in any order.
func grantsKey(grants []*policyv1.Grant) string {
	keys := make([]string, len(grants))
	for i, g := range grants {
		// Map keys are sorted, and strings always encode.
		data, _ := json.Marshal([]any{g.GetPermission(), g.GetScope()})
		keys[i] = string(data)
	}
	return strings.Join(uniqueSorted(keys), "\n")
}
