// SPDX-License-Identifier: Apache-2.0
package policy

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/log"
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
				errs = append(errs, fmt.Errorf("groups[%q][%d]: %q: group members cannot contain \"*\"", g, i, m))
			}
		}
	}
	for i, r := range p.Flow {
		for j, pr := range r.Principals {
			if kind, _ := classify(pr); kind == entryInvalid {
				errs = append(errs, fmt.Errorf("flow[%d].principals[%d]: %q: \"*\" must stand alone or be the last character after a name prefix", i, j, pr))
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
	return nil
}

// warnIgnored logs the entries of a loaded policy that match nobody.
func (p *Policy) warnIgnored(source string) {
	for _, err := range p.globErrors() {
		log.Warn("policy entry matches nobody", "source", source, "err", err)
	}
}

// nameProtected reports whether a caller called name is, or is matched by, one
// of the protected principals.
func nameProtected(principals map[string]bool, name string) bool {
	if principals[name] {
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

// MatchesPrefixRule reports whether a rule names subject through a prefix.
func (p *Policy) MatchesPrefixRule(subject string) bool {
	if p == nil || subject == "" {
		return false
	}
	for _, r := range p.Flow {
		for _, pr := range r.Principals {
			if kind, prefix := classify(pr); kind == entryPrefix && strings.HasPrefix(subject, prefix) {
				return true
			}
		}
	}
	return false
}
