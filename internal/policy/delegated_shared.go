// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// holding is one principal having a privileged capability in one scope.
type holding struct{ capability, project, instances, principal string }

// privilegedHoldings lists who has what the capabilities list marks privileged.
// A group counts itself, for the people a sign-in puts in it, and its members.
func privilegedHoldings(p *Policy) map[holding]bool {
	out := map[holding]bool{}
	for _, r := range p.Flow {
		for _, c := range r.Capabilities {
			if c != "*" && !sharedByCapability[c].privileged {
				continue
			}
			h := holding{capability: c, project: r.Project, instances: strings.Join(uniqueSorted(r.Instances), ",")}
			for _, entry := range r.Principals {
				h.principal = entry
				out[h] = true
				if g, ok := strings.CutPrefix(entry, "group:"); ok {
					for _, h.principal = range p.Groups[g] {
						out[h] = true
					}
				}
			}
		}
	}
	return out
}

// samePrivileged rejects a change of who holds a privileged capability.
func samePrivileged(before, after *Policy) error {
	was, is := privilegedHoldings(before), privilegedHoldings(after)
	for _, x := range []struct{ some, others map[holding]bool }{{is, was}, {was, is}} {
		for h := range x.some {
			if !x.others[h] {
				return fmt.Errorf("%w: only %s may change who holds a privileged permission (%s)", domain.ErrPermissionDenied, CapPolicySuperAdmin, sharedOrStar(h.capability))
			}
		}
	}
	return nil
}

func sharedOrStar(capability string) string {
	if capability == "*" {
		return capability
	}
	return sharedName(capability)
}

// sameOtherKeys rejects a change of any top-level key but groups and rules,
// except for new tests beside all those there were.
func sameOtherKeys(before, after *Policy) error {
	was, err := otherKeys(before.source)
	if err != nil {
		return err
	}
	is, err := otherKeys(after.source)
	if err != nil {
		return err
	}
	// Compared by what they say: a structured save writes tests anew.
	if !hasErrors(before.testIssues) && !hasErrors(after.testIssues) && keepsTests(before.tests, after.tests) {
		delete(was, "tests")
		delete(is, "tests")
	}
	for _, x := range []struct{ some, others map[string]string }{{is, was}, {was, is}} {
		for _, key := range sortedKeys(x.some) {
			if v, ok := x.others[key]; !ok || v != x.some[key] {
				return fmt.Errorf("%w: only %s may change %q in the policy document", domain.ErrPermissionDenied, CapPolicySuperAdmin, key)
			}
		}
	}
	return nil
}

// keepsTests reports whether after has every test of before, in any order.
func keepsTests(before, after []AssertionTest) bool {
	left := map[string]int{}
	key := func(t AssertionTest) string {
		b, _ := json.Marshal(t)
		return string(b)
	}
	for _, t := range after {
		left[key(t)]++
	}
	for _, t := range before {
		k := key(t)
		if left[k] == 0 {
			return false
		}
		left[k]--
	}
	return true
}

// otherKeys returns the values in source that are not groups or rules.
func otherKeys(source []byte) (map[string]string, error) {
	members, _, err := rootMembers(source)
	if err != nil {
		return nil, fmt.Errorf("read policy source: %w", err)
	}
	out := map[string]string{}
	for key, i := range lastMembers(members) {
		if key != "groups" && key != "flow" {
			out[key] = plain(members[i].value)
		}
	}
	return out, nil
}
