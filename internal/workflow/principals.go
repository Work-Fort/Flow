// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WithPrincipals sets the optional Hive principal directory, used to resolve
// usernames to principals. Returns s for chaining.
func (s *Service) WithPrincipals(dir domain.PrincipalDirectory) *Service {
	s.principals = dir
	return s
}

// Principals returns the principal directory, or nil when none is configured.
func (s *Service) Principals() domain.PrincipalDirectory {
	if s == nil {
		return nil
	}
	return s.principals
}

// listPrincipals returns the directory, or nil when it is not configured or
// not available.
func (s *Service) listPrincipals(ctx context.Context) []domain.Principal {
	if s == nil || s.principals == nil {
		return nil
	}
	list, err := s.principals.ListPrincipals(ctx)
	if err != nil {
		return nil
	}
	return list
}

// NormalizeAssignee returns the canonical principal for an assignee: when v
// is not already a directory principal and matches exactly one directory
// entry's username (case-insensitively), that entry's principal (OIDC sub of
// a user, agent ID of an agent). Otherwise, or without a directory, v as
// given.
func (s *Service) NormalizeAssignee(ctx context.Context, v string) string {
	if strings.TrimSpace(v) == "" {
		return v
	}
	list := s.listPrincipals(ctx)
	var match string
	n := 0
	for _, p := range list {
		if p.Principal == v {
			return v
		}
		if strings.EqualFold(p.Username, strings.TrimSpace(v)) {
			match = p.Principal
			n++
		}
	}
	if n == 1 {
		return match
	}
	return v
}

// AssigneeAliases returns the values an item assigned to who may store:
// who itself and, for each directory entry whose principal or username is
// who (case-insensitively for usernames), its principal and username.
func (s *Service) AssigneeAliases(ctx context.Context, who string) []string {
	who = strings.TrimSpace(who)
	if who == "" {
		return nil
	}
	out := []string{who}
	add := func(v string) {
		if v == "" {
			return
		}
		for _, o := range out {
			if o == v {
				return
			}
		}
		out = append(out, v)
	}
	for _, p := range s.listPrincipals(ctx) {
		if p.Principal == who || strings.EqualFold(p.Username, who) {
			add(p.Principal)
			add(p.Username)
		}
	}
	return out
}

// CallerAliases returns ids followed by the directory aliases of each: for an
// entry whose principal is the id, or the only entry whose username is the id
// (case-insensitively), its principal and username. The order of ids is kept,
// so ids[0] stays first.
func (s *Service) CallerAliases(ctx context.Context, ids []string) []string {
	out := make([]string, 0, len(ids))
	add := func(v string) {
		if v == "" {
			return
		}
		for _, o := range out {
			if o == v {
				return
			}
		}
		out = append(out, v)
	}
	for _, id := range ids {
		add(id)
	}
	list := s.listPrincipals(ctx)
	if len(list) == 0 {
		return out
	}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			continue
		}
		var byName []domain.Principal
		found := false
		for _, p := range list {
			if p.Principal == id {
				add(p.Principal)
				add(p.Username)
				found = true
			} else if strings.EqualFold(p.Username, strings.TrimSpace(id)) {
				byName = append(byName, p)
			}
		}
		if !found && len(byName) == 1 {
			add(byName[0].Principal)
			add(byName[0].Username)
		}
	}
	return out
}
