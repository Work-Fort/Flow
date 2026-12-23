// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	policyv1 "github.com/Work-Fort/Proto/gen/go/workfort/policy/v1"
	"github.com/tailscale/hujson"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AssertionTest is a check in the policy document itself ("tests"): Principal
// must have every permission in Allow and none in Deny. It runs before every
// save through the shared policy API. TestCase is the older form, in a file of its own.
type AssertionTest struct {
	Name      string `json:"name,omitempty"`
	Principal string `json:"principal"`
	// Resource has the scope keys "project" (name or ID) and "instance" (ID or
	// key).
	Resource map[string]string `json:"resource,omitempty"`
	Allow    []string          `json:"allow,omitempty"`
	Deny     []string          `json:"deny,omitempty"`
}

// readTests returns the tests of a policy document that Parse accepts.
func readTests(source []byte) ([]AssertionTest, []*policyv1.ValidationIssue) {
	var top map[string]json.RawMessage
	std, err := hujson.Standardize(bytes.Clone(source))
	if err == nil {
		err = json.Unmarshal(std, &top)
	}
	var tests []AssertionTest
	if raw := top["tests"]; err == nil && len(raw) > 0 {
		err = decodeStrict(raw, &tests)
	}
	var issues issueList
	if err != nil {
		issues.failf("invalid_test", "tests", "tests: %v", err)
		return nil, issues
	}
	checkTests(tests, &issues)
	return tests, issues
}

func checkTests(tests []AssertionTest, issues *issueList) {
	for i, t := range tests {
		at := fmt.Sprintf("tests[%d]", i)
		if kind, _ := classify(t.Principal); kind != entryExact || t.Principal == "" || t.Principal != strings.TrimSpace(t.Principal) || strings.HasPrefix(t.Principal, "team:") {
			issues.failf("invalid_principal", at+".principal", "%s: %q must be the name of one person or agent", at, t.Principal)
		}
		for _, key := range sortedKeys(t.Resource) {
			if key != scopeProject && key != scopeInstance {
				issues.failf(codeUnknownScopeKey, at+".resource", "%s: Flow has no scope key %q", at, key)
			} else if t.Resource[key] == "" {
				issues.failf(codeInvalidPattern, at+".resource", "%s: the %s is empty", at, key)
			}
		}
		if len(t.Allow)+len(t.Deny) == 0 {
			issues.failf("invalid_test", at, "%s: a test needs a permission in allow or deny", at)
		}
		for _, list := range []struct {
			key   string
			names []string
		}{{"allow", t.Allow}, {"deny", t.Deny}} {
			for j, name := range list.names {
				path := fmt.Sprintf("%s.%s[%d]", at, list.key, j)
				if c, alias := capabilityNamed(name); c == "" {
					issues.failf(codeUnknownPermission, path, "%s: unknown permission %q", path, name)
				} else if alias {
					issues.warnf(codeAlias, path, "%s: %q is an older name of %q", path, name, sharedName(c))
				}
			}
		}
	}
}

// runTests runs the tests of p that have no error. A test knows only names: a
// rule for "self", or for a group that only a sign-in gives, never applies.
func (m *Manager) runTests(ctx context.Context, p *Policy) ([]*policyv1.AssertionResult, error) {
	var out []*policyv1.AssertionResult
	for i, t := range p.tests {
		var issues issueList
		checkTests([]AssertionTest{t}, &issues)
		if hasErrors(issues) {
			continue
		}
		target, err := m.testTarget(ctx, t.Resource)
		if err != nil {
			return nil, err
		}
		run := func(name string, want bool) {
			c, _ := capabilityNamed(name)
			res := &policyv1.AssertionResult{
				TestIndex: uint32(i), //nolint:gosec // an index
				TestName:  t.Name, Principal: t.Principal, Resource: t.Resource, Permission: sharedName(c), WantAllowed: want,
				Allowed: p.Can(t.Principal, t.Principal, nil, c, target, ProjectRef{}),
			}
			res.Passed = res.Allowed == want
			if res.Allowed {
				res.Sources = p.ruleSources(t.Principal, c, target)
			}
			out = append(out, res)
		}
		for _, name := range t.Allow {
			run(name, true)
		}
		for _, name := range t.Deny {
			run(name, false)
		}
	}
	return out, nil
}

// testTarget looks up what a test acts on. What does not exist keeps the form
// that it was given in.
func (m *Manager) testTarget(ctx context.Context, resource map[string]string) (ProjectRef, error) {
	var target ProjectRef
	if ref := resource[scopeProject]; ref != "" {
		get := m.store.GetProjectByName
		target.Name = ref
		if domain.LooksLikeProjectID(ref) {
			get, target = m.store.GetProject, ProjectRef{ID: ref}
		}
		project, err := get(ctx, ref)
		if err == nil {
			target = RefOf(project)
		} else if !errors.Is(err, domain.ErrNotFound) {
			return target, fmt.Errorf("look up project %s: %w", ref, err)
		}
	}
	if ref := resource[scopeInstance]; ref != "" {
		get := m.store.GetInstanceByKey
		inst := InstanceRef{Key: ref}
		if domain.LooksLikeInstanceID(ref) {
			get, inst = m.store.GetInstance, InstanceRef{ID: ref}
		}
		found, err := get(ctx, ref)
		if err == nil {
			target = target.In(found)
		} else if errors.Is(err, domain.ErrNotFound) {
			target.Instance = inst
		} else {
			return target, fmt.Errorf("look up instance %s: %w", ref, err)
		}
	}
	return target, nil
}

// ruleSources lists the rules that give capability on target to principal.
func (p *Policy) ruleSources(principal, capability string, target ProjectRef) []*policyv1.GrantSource {
	var out []*policyv1.GrantSource
	for i, r := range p.Flow {
		for _, c := range r.Capabilities {
			for _, entry := range r.Principals {
				one := r
				one.Principals, one.Capabilities = []string{entry}, []string{c}
				if !(&Policy{Groups: p.Groups, Flow: []Rule{one}}).Can(principal, principal, nil, capability, target, ProjectRef{}) {
					continue
				}
				id := r.ID
				if id == "" {
					id = fmt.Sprintf("rules[%d]", i)
				}
				out = append(out, &policyv1.GrantSource{Kind: "rule", Rule: id, MatchedPrincipal: entry, Grant: one.sourceGrant(capability, target)})
			}
		}
	}
	return out
}

// sourceGrant returns the grant of r, a rule with one capability, that gives
// capability on target.
func (r Rule) sourceGrant(capability string, target ProjectRef) *policyv1.Grant {
	if r.limited() {
		for _, inst := range r.Instances {
			one := r
			one.Instances = []string{inst}
			if one.matchInstance(target.Instance) {
				return one.sharedGrants()[0]
			}
		}
	}
	grants := r.sharedGrants()
	for _, g := range grants {
		if g.GetPermission() == sharedName(capability) {
			return g
		}
	}
	return grants[0]
}
