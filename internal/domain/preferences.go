// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// UserPreferences are one user's preferences. A nil field is not set: its
// default applies.
type UserPreferences struct {
	// BadgeDueWithin limits the action badge, and what the action queue shows
	// at first, to items due within this window from now. Nil is no limit.
	BadgeDueWithin *time.Duration
	// NoticeMentions are the kinds of chat notice that may tag the user.
	NoticeMentions NoticeMentions
	// QuickViewDiscussionHidden hides the discussion in the quick view.
	QuickViewDiscussionHidden *bool
	// WorkspaceViews is the view chosen for each board, by instance ID.
	WorkspaceViews map[string]string
	// WorkspaceScopes is what each board shows, by instance ID: WorkspaceScopeActive
	// or WorkspaceScopeAll.
	WorkspaceScopes map[string]string
}

// The scopes of a board: items of active milestones, or all items.
const (
	WorkspaceScopeActive = "active"
	WorkspaceScopeAll    = "all"
)

// Limits of WorkspaceViews and WorkspaceScopes, each; lengths are in bytes.
const (
	MaxWorkspacePreferences        = 1000
	MaxWorkspacePreferenceKeyLen   = 128
	MaxWorkspacePreferenceValueLen = 64
)

// ValidateWorkspacePreferences checks changes to WorkspaceViews and
// WorkspaceScopes. An empty value, which removes the entry, is valid.
func ValidateWorkspacePreferences(views, scopes map[string]string) error {
	for _, m := range []struct {
		name    string
		entries map[string]string
	}{{"workspace_views", views}, {"workspace_scopes", scopes}} {
		if len(m.entries) > MaxWorkspacePreferences {
			return fmt.Errorf("%w: %s holds at most %d entries", ErrValidation, m.name, MaxWorkspacePreferences)
		}
		for k, v := range m.entries {
			if k == "" || len(k) > MaxWorkspacePreferenceKeyLen || strings.ContainsRune(k, 0) {
				return fmt.Errorf("%w: a key of %s must be an instance ID of 1 to %d bytes", ErrValidation, m.name, MaxWorkspacePreferenceKeyLen)
			}
			if len(v) > MaxWorkspacePreferenceValueLen || strings.ContainsRune(v, 0) {
				return fmt.Errorf("%w: a value of %s must be at most %d bytes", ErrValidation, m.name, MaxWorkspacePreferenceValueLen)
			}
		}
	}
	for _, v := range scopes {
		if v != "" && v != WorkspaceScopeActive && v != WorkspaceScopeAll {
			return fmt.Errorf("%w: a value of workspace_scopes must be %s or %s", ErrValidation, WorkspaceScopeActive, WorkspaceScopeAll)
		}
	}
	return nil
}

// NoticeKind is a kind of chat notice a person can choose to be tagged by.
type NoticeKind string

// The kinds of chat notice. NoticeStatus is every notice that is none of the
// others: step changes, workers, CI, releases and rules.
const (
	NoticeComments  NoticeKind = "comments"
	NoticeReviews   NoticeKind = "reviews"
	NoticeStatus    NoticeKind = "status"
	NoticeGateCards NoticeKind = "gate_cards"
)

// NoticeMentions says for each kind of chat notice whether it tags a person:
// true also for items they requested or are assigned to, false never, and nil
// (not set) only where an operator configured the mention.
type NoticeMentions struct {
	Comments, Reviews, Status, GateCards *bool
}

// Of returns the choice for kind, nil when it is not set.
func (m NoticeMentions) Of(kind NoticeKind) *bool {
	switch kind {
	case NoticeComments:
		return m.Comments
	case NoticeReviews:
		return m.Reviews
	case NoticeStatus:
		return m.Status
	case NoticeGateCards:
		return m.GateCards
	}
	return nil
}

// PreferencePrincipal is the name preferences are stored under: names are
// compared without regard to case.
func PreferencePrincipal(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// ItemDueAt reads due_at of a work item's fields: an RFC 3339 time, or a date,
// which means its start in UTC. It reports false when there is none or it can't
// be read as a time.
func ItemDueAt(fields json.RawMessage) (time.Time, bool) {
	var f struct {
		DueAt any `json:"due_at"`
	}
	if len(fields) == 0 || json.Unmarshal(fields, &f) != nil {
		return time.Time{}, false
	}
	s, _ := f.DueAt.(string)
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339, time.DateOnly} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// EntersDueWindow returns when an item with these fields comes within the given
// time of its due_at; a moment that has passed means it is within it now, as an
// overdue item is. It reports false for an item without a readable due_at, which
// is always within it.
func EntersDueWindow(fields json.RawMessage, within time.Duration) (time.Time, bool) {
	due, ok := ItemDueAt(fields)
	return due.Add(-within), ok
}
