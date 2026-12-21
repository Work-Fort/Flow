// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AdminGroup is protected even when no rule references it.
const AdminGroup = "admin"

const wildcardPrincipal = "*"

// privilegedCapabilities make a rule immutable for delegated operators.
var privilegedCapabilities = []string{"*", CapPolicySuperAdmin, CapPolicyOperate}

// wildcardForbidden may not be granted to "*" or a prefix by a delegated
// operator: each one lets any caller gain or exercise administrative power.
var wildcardForbidden = []string{"*", CapPolicySuperAdmin, CapPolicyOperate, CapPolicyRead, "bot:manage", CapProviderManage, "forge:merge", CapWorkerTraceRead}

// ProtectedGroups returns "admin" plus every group that a rule grants "*",
// policy:super_admin, or policy:operate.
func ProtectedGroups(p *Policy) map[string]bool {
	out := map[string]bool{AdminGroup: true}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !hasAny(r.Capabilities, privilegedCapabilities) {
			continue
		}
		for _, pr := range r.Principals {
			if g, ok := strings.CutPrefix(pr, "group:"); ok {
				out[g] = true
			}
		}
	}
	return out
}

// ProtectedPrincipals returns the bootstrap admins, every principal a rule
// names with "*" or policy:super_admin, every prefix a rule grants a privileged
// capability, and every member of a protected group. A prefix ("ops-*")
// protects all names it matches; test names with IsProtectedPrincipal.
func ProtectedPrincipals(p *Policy, bootstrapAdmins []string) map[string]bool {
	out := make(map[string]bool)
	for _, a := range bootstrapAdmins {
		out[a] = true
	}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !hasAny(r.Capabilities, privilegedCapabilities) {
			continue
		}
		super := hasAny(r.Capabilities, []string{"*", CapPolicySuperAdmin})
		for _, pr := range r.Principals {
			switch kind, _ := classify(pr); kind {
			case entryPrefix:
				out[pr] = true
			case entryExact, entryAny:
				if super {
					out[pr] = true
				}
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

// Protected reports whether rule is off limits to delegated operators: it
// grants a privileged capability, or names a protected principal or group.
func Protected(rule Rule, principals, groups map[string]bool) bool {
	if hasAny(rule.Capabilities, privilegedCapabilities) {
		return true
	}
	for _, pr := range rule.Principals {
		if g, ok := strings.CutPrefix(pr, "group:"); ok {
			if groups[g] {
				return true
			}
		} else if entryProtected(principals, pr) {
			return true
		}
	}
	return false
}

// ValidateDelegatedChange rejects any change from before to after that a
// holder of policy:operate (without policy:super_admin) may not make.
func ValidateDelegatedChange(before, after *Policy, bootstrapAdmins []string) error {
	if before == nil {
		before = &Policy{}
	}
	if after == nil {
		return fmt.Errorf("%w: delegated change removes the policy", domain.ErrPermissionDenied)
	}
	groups := ProtectedGroups(before)
	principals := ProtectedPrincipals(before, bootstrapAdmins)

	for _, g := range sortedKeys(groups) {
		oldMembers, oldOK := before.Groups[g]
		newMembers, newOK := after.Groups[g]
		if oldOK != newOK || !slices.Equal(uniqueSorted(oldMembers), uniqueSorted(newMembers)) {
			return fmt.Errorf("%w: group %q is protected", domain.ErrPermissionDenied, g)
		}
	}
	for _, pr := range membersOf(before, after) {
		if nameProtected(principals, pr) && !slices.Equal(groupsOf(before, pr), groupsOf(after, pr)) {
			return fmt.Errorf("%w: group memberships of protected principal %q cannot change", domain.ErrPermissionDenied, pr)
		}
	}

	// Compare rules as multisets: order carries no meaning.
	remaining := make(map[string]int, len(before.Flow))
	for _, r := range before.Flow {
		remaining[ruleKey(r)]++
	}
	var added []Rule
	for _, r := range after.Flow {
		if k := ruleKey(r); remaining[k] > 0 {
			remaining[k]--
		} else {
			added = append(added, r)
		}
	}
	for _, r := range before.Flow {
		if remaining[ruleKey(r)] > 0 && Protected(r, principals, groups) {
			return fmt.Errorf("%w: rule %q is protected", domain.ErrPermissionDenied, r.ID)
		}
	}
	for _, r := range added {
		if Protected(r, principals, groups) {
			return fmt.Errorf("%w: rule %q grants a privileged capability or names a protected principal or group", domain.ErrPermissionDenied, r.ID)
		}
		if slices.ContainsFunc(r.Principals, openEnded) && hasAny(r.Capabilities, wildcardForbidden) {
			return fmt.Errorf("%w: rule %q grants an administrative capability to an open-ended set of principals", domain.ErrPermissionDenied, r.ID)
		}
	}
	return nil
}

func hasAny(have, want []string) bool {
	return slices.ContainsFunc(have, func(c string) bool { return slices.Contains(want, c) })
}

// openEnded reports whether a rule principal can match callers that do not
// exist yet.
func openEnded(principal string) bool {
	kind, _ := classify(principal)
	return kind == entryAny || kind == entryPrefix
}

// membersOf returns every group member named in the given policies.
func membersOf(policies ...*Policy) []string {
	set := map[string]bool{}
	for _, p := range policies {
		for _, members := range p.Groups {
			for _, m := range members {
				set[m] = true
			}
		}
	}
	return sortedKeys(set)
}

func groupsOf(p *Policy, principal string) []string {
	var out []string
	for g, members := range p.Groups {
		if slices.Contains(members, principal) {
			out = append(out, g)
		}
	}
	sort.Strings(out)
	return out
}

func ruleKey(r Rule) string {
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
