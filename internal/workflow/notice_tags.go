// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// noticeTags returns the handles a notice of kind about item (nil for none)
// mentions, given the ones an operator configured for it:
//
//   - a configured handle, unless it is a person who turned the kind off;
//   - the item's requester and assignee, if they are people who turned it on.
//
// Agents, and handles the principal directory doesn't know, stay as
// configured, so preferences never cost an agent its wake.
func (s *Service) noticeTags(ctx context.Context, kind domain.NoticeKind, item *domain.WorkItem, configured []string) []string {
	owners := itemOwners(item)
	if len(configured) == 0 && len(owners) == 0 {
		return configured
	}
	dir := s.listPrincipals(ctx)
	out := make([]string, 0, len(configured))
	add := func(h string) {
		if !slices.ContainsFunc(out, func(o string) bool { return sameHandle(o, h) }) {
			out = append(out, h)
		}
	}
	for _, h := range configured {
		if p := directoryPerson(dir, h); p != nil {
			if on := s.noticeChoice(ctx, p, kind); on != nil && !*on {
				continue
			}
		}
		add(h)
	}
	for _, h := range owners {
		if p := directoryPerson(dir, h); p != nil {
			if on := s.noticeChoice(ctx, p, kind); on != nil && *on {
				add(personHandle(p))
			}
		}
	}
	return out
}

// itemOwners are the item's requester (or requested_by) and assignee.
func itemOwners(item *domain.WorkItem) []string {
	if item == nil {
		return nil
	}
	owners := []string(hookMentions("requester", item))
	if a := strings.TrimSpace(item.AssignedAgentID); a != "" {
		owners = append(owners, a)
	}
	return owners
}

// noticeChoice is what person chose for notices of kind, nil when they chose
// nothing or it can't be read.
func (s *Service) noticeChoice(ctx context.Context, person *domain.Principal, kind domain.NoticeKind) *bool {
	// The API stores preferences under the caller's username.
	prefs, err := s.store.GetUserPreferences(ctx, personHandle(person))
	if err != nil {
		log.Warn("chat notice: preferences not read; using the default", "person", person.Principal, "err", err)
		return nil
	}
	return prefs.NoticeMentions.Of(kind)
}

// personHandle is the chat handle of a person: their username, or their
// principal without one.
func personHandle(p *domain.Principal) string {
	return cmpOr(strings.TrimSpace(p.Username), p.Principal)
}

// directoryPerson returns the person a handle or principal names, or nil when
// it names an agent, nobody, or more than one person.
func directoryPerson(dir []domain.Principal, h string) *domain.Principal {
	subject, ok := userSubject(dir, strings.TrimPrefix(strings.TrimSpace(h), "@"))
	if !ok {
		return nil
	}
	i := slices.IndexFunc(dir, func(p domain.Principal) bool { return p.Kind == "user" && p.Principal == subject })
	if i < 0 {
		return nil
	}
	return &dir[i]
}
