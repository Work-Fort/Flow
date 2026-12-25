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

// adminCapabilities make their holder an admin: a delegated one with
// policy:operate, or a super admin.
var adminCapabilities = []string{"*", CapPolicySuperAdmin, CapPolicyOperate}

// grantsPrivileged reports whether r names "*" or a capability that the
// capabilities list marks privileged.
func grantsPrivileged(r Rule) bool {
	return slices.ContainsFunc(r.Capabilities, protectedCapability)
}

func protectedCapability(c string) bool { return c == "*" || sharedByCapability[c].privileged }

// groupsGranted returns the groups that a rule accepted by match names.
func groupsGranted(p *Policy, match func(Rule) bool) map[string]bool {
	out := map[string]bool{}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !match(r) {
			continue
		}
		for _, pr := range r.Principals {
			if g, ok := strings.CutPrefix(pr, groupPrefix); ok {
				out[g] = true
			}
		}
	}
	return out
}

// adminGroups returns "admin" plus every group whose members are admins.
func adminGroups(p *Policy) map[string]bool {
	out := groupsGranted(p, func(r Rule) bool { return hasAny(r.Capabilities, adminCapabilities) })
	out[AdminGroup] = true
	return out
}

// ProtectedGroups returns the groups that delegated operators may not change:
// "admin", every group that a rule grants a privileged capability, and every
// group with an admin in it.
func ProtectedGroups(p *Policy, bootstrapAdmins []string) map[string]bool {
	out := groupsGranted(p, grantsPrivileged)
	out[AdminGroup] = true
	if p == nil {
		return out
	}
	a := adminsOf(p, bootstrapAdmins)
	for g := range p.Groups {
		if a.inGroup(g, p) {
			out[g] = true
		}
	}
	return out
}

// ProtectedPrincipals returns the admins: the bootstrap ones, every principal
// and prefix that a rule grants "*", policy:super_admin or policy:operate, and
// every member of a group with one of these. A prefix ("ops-*") protects all
// names it matches; test names with IsProtectedPrincipal.
func ProtectedPrincipals(p *Policy, bootstrapAdmins []string) map[string]bool {
	out := make(map[string]bool)
	for _, a := range bootstrapAdmins {
		out[a] = true
	}
	if p == nil {
		return out
	}
	for _, r := range p.Flow {
		if !hasAny(r.Capabilities, adminCapabilities) {
			continue
		}
		for _, pr := range r.Principals {
			switch kind, _ := classify(pr); kind {
			case entryPrefix, entryExact:
				out[pr] = true
			case entryAny:
				// "*" on some projects makes nobody an admin.
				if r.everyProject() {
					out[pr] = true
				}
			}
		}
	}
	for g := range adminGroups(p) {
		for _, m := range p.Groups[g] {
			out[m] = true
		}
	}
	return out
}

// admins are the admins of a policy, as far as Flow can tell from names.
type admins struct{ principals, groups map[string]bool }

func adminsOf(p *Policy, bootstrapAdmins []string) admins {
	return admins{principals: ProtectedPrincipals(p, bootstrapAdmins), groups: adminGroups(p)}
}

// add adds an admin who is signed in: their sign-in may give them names and
// groups that the policy does not connect with their rights.
func (a admins) add(c Caller) {
	for _, name := range []string{c.Subject, c.Username} {
		if name != "" {
			a.principals[name] = true
		}
	}
	for _, g := range c.Groups {
		if g = strings.TrimSpace(g); g != "" {
			a.groups[g] = true
		}
	}
}

// inGroup reports whether an admin is in the group, in any of the policies.
func (a admins) inGroup(group string, policies ...*Policy) bool {
	return a.groups[group] || slices.ContainsFunc(policies, func(p *Policy) bool {
		return slices.ContainsFunc(p.Groups[group], func(m string) bool { return nameProtected(a.principals, m) })
	})
}

// matchedBy reports whether r applies to an admin, with the groups of any of
// the policies. Flow does not know who is in a team, so an admin may be.
func (a admins) matchedBy(r Rule, policies ...*Policy) bool {
	return slices.ContainsFunc(r.Principals, func(entry string) bool {
		switch kind, name := classify(entry); {
		case kind == entryAny, isTeam(entry):
			return true
		case kind == entryGroup:
			return a.inGroup(name, policies...)
		default:
			return entryProtected(a.principals, entry)
		}
	})
}

// ProtectedRules reports for each rule of p whether it is off limits to
// delegated operators: it grants a privileged capability or applies to an admin.
func ProtectedRules(p *Policy, bootstrapAdmins []string) []bool {
	a := adminsOf(p, bootstrapAdmins)
	out := make([]bool, len(p.Flow))
	for i, r := range p.Flow {
		out[i] = grantsPrivileged(r) || a.matchedBy(r, p)
	}
	return out
}

// ValidateDelegatedChange rejects any change from before to after that caller,
// who holds policy:operate without policy:super_admin, may not make: one of a
// rule or group that applies to an admin (caller included) before or after it,
// or of who holds a privileged capability.
func ValidateDelegatedChange(before, after *Policy, bootstrapAdmins []string, caller Caller) error {
	if before == nil {
		before = &Policy{}
	}
	if after == nil {
		return fmt.Errorf("%w: delegated change removes the policy", domain.ErrPermissionDenied)
	}
	// Nobody becomes or stops being an admin: that changes who holds a
	// privileged capability. So the admins before are those after.
	a := adminsOf(before, bootstrapAdmins)
	a.add(caller)

	names := map[string]bool{}
	for _, p := range []*Policy{before, after} {
		for g := range p.Groups {
			names[g] = true
		}
	}
	for _, g := range sortedKeys(names) {
		oldMembers, oldOK := before.Groups[g]
		newMembers, newOK := after.Groups[g]
		if oldOK == newOK && slices.Equal(uniqueSorted(oldMembers), uniqueSorted(newMembers)) {
			continue
		}
		if a.inGroup(g, before, after) {
			return fmt.Errorf("%w: only %s may change group %q: it applies to an admin", domain.ErrPermissionDenied, CapPolicySuperAdmin, g)
		}
	}

	// Compare rules as multisets: order carries no meaning.
	remaining := make(map[string]int, len(before.Flow))
	for _, r := range before.Flow {
		remaining[ruleKey(r)]++
	}
	var changed []Rule
	for _, r := range after.Flow {
		if k := ruleKey(r); remaining[k] > 0 {
			remaining[k]--
		} else {
			changed = append(changed, r)
		}
	}
	for _, r := range before.Flow {
		if remaining[ruleKey(r)] > 0 {
			changed = append(changed, r)
		}
	}
	for _, r := range changed {
		if grantsPrivileged(r) {
			return fmt.Errorf("%w: only %s may change rule %q: it grants a privileged permission", domain.ErrPermissionDenied, CapPolicySuperAdmin, r.ID)
		}
		if a.matchedBy(r, before, after) {
			return fmt.Errorf("%w: only %s may change rule %q: it applies to an admin, or may do so (\"*\" and teams)", domain.ErrPermissionDenied, CapPolicySuperAdmin, r.ID)
		}
	}
	return samePrivileged(before, after)
}

func hasAny(have, want []string) bool {
	return slices.ContainsFunc(have, func(c string) bool { return slices.Contains(want, c) })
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
