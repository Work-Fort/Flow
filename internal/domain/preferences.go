// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"strings"
	"time"
)

// UserPreferences are one user's preferences. A nil field is not set: its
// default applies.
type UserPreferences struct {
	// BadgeDueWithin limits the action badge to items due within this window
	// from now. Nil counts every item.
	BadgeDueWithin *time.Duration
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
