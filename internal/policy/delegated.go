// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AdminGroup is the group that by convention holds a fort's super admins. Its
// name alone gives nothing: only rules do.
const AdminGroup = "admin"

const wildcardPrincipal = "*"

// protectedCapability reports whether c is "*" or a capability that the
// capabilities list marks privileged.
func protectedCapability(c string) bool { return c == "*" || sharedByCapability[c].privileged }

// grantsSuperAdmin reports whether r names policy:super_admin, on any project,
// or gives "*" on all projects. Only a super admin may change such a rule.
func grantsSuperAdmin(r Rule) bool {
	return slices.Contains(r.Capabilities, CapPolicySuperAdmin) || r.everyProject() && slices.Contains(r.Capabilities, "*")
}

// ProtectedGroups returns the groups that only a super admin may change: those
// that a rule makes super admins.
func ProtectedGroups(p *Policy) map[string]bool {
	out := map[string]bool{}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !grantsSuperAdmin(r) {
			continue
		}
		for _, entry := range r.Principals {
			if kind, name := classify(entry); kind == entryGroup {
				out[name] = true
			}
		}
	}
	return out
}

// ProtectedPrincipals returns the super admins: the bootstrap ones, every
// principal and prefix that a rule makes one, and every member of a group that
// a rule makes one. A prefix ("ops-*") protects all names it matches; test names
// with IsProtectedPrincipal. Members of teams are not listed.
func ProtectedPrincipals(p *Policy, bootstrapAdmins []string) map[string]bool {
	out := make(map[string]bool)
	for _, a := range bootstrapAdmins {
		out[a] = true
	}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !grantsSuperAdmin(r) {
			continue
		}
		for _, entry := range r.Principals {
			if kind, _ := classify(entry); kind != entryGroup && kind != entryInvalid && !isTeam(entry) {
				out[entry] = true
			}
		}
	}
	for g := range ProtectedGroups(p) {
		for _, m := range p.Groups[g] {
			out[m] = true
		}
	}
	return out
}

// ProtectedRules reports for each rule of p whether only a super admin may
// change it: it makes its principals super admins.
func ProtectedRules(p *Policy) []bool {
	out := make([]bool, len(p.Flow))
	for i, r := range p.Flow {
		out[i] = grantsSuperAdmin(r)
	}
	return out
}

// ValidateDelegatedChange rejects a change from before to after that a caller
// with policy:operate and without policy:super_admin may not make: one of a rule
// or group that makes super admins, or of who is one. They may make any other.
func ValidateDelegatedChange(before, after *Policy) error {
	if before == nil {
		before = &Policy{}
	}
	if after == nil {
		return fmt.Errorf("%w: delegated change removes the policy", domain.ErrPermissionDenied)
	}

	// Compare rules as multisets: order carries no meaning.
	remaining := map[string]int{}
	for _, r := range before.Flow {
		if grantsSuperAdmin(r) {
			remaining[ruleKey(r)]++
		}
	}
	refused := func(r Rule) error {
		return fmt.Errorf("%w: only %s may change rule %q: it makes its principals super admins", domain.ErrPermissionDenied, CapPolicySuperAdmin, r.ID)
	}
	for _, r := range after.Flow {
		if !grantsSuperAdmin(r) {
			continue
		}
		if k := ruleKey(r); remaining[k] > 0 {
			remaining[k]--
		} else {
			return refused(r)
		}
	}
	for _, r := range before.Flow {
		if grantsSuperAdmin(r) && remaining[ruleKey(r)] > 0 {
			return refused(r)
		}
	}

	// The rules that make super admins are the same now, so their groups are too.
	for _, g := range sortedKeys(ProtectedGroups(before)) {
		oldMembers, oldOK := before.Groups[g]
		newMembers, newOK := after.Groups[g]
		if oldOK != newOK || !slices.Equal(uniqueSorted(oldMembers), uniqueSorted(newMembers)) {
			return fmt.Errorf("%w: only %s may change group %q: its members are super admins", domain.ErrPermissionDenied, CapPolicySuperAdmin, g)
		}
	}
	return nil
}

// ruleKey identifies what a rule says, without its ID: an import of a document
// without IDs gives every rule a new one.
func ruleKey(r Rule) string {
	r.ID = ""
	r.Principals, r.Capabilities, r.Instances = uniqueSorted(r.Principals), uniqueSorted(r.Capabilities), uniqueSorted(r.Instances)
	b, _ := json.Marshal(r)
	return string(b)
}

func uniqueSorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
