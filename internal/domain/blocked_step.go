// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"time"
)

// HumanActionBlockedStepID is the step of the built-in human-action template
// whose items wait for someone other than their assignee.
const HumanActionBlockedStepID = "stp_ha_blocked"

// blockedReturns is how long before its due time a blocked item needs its
// assignee again. Flow doesn't know their time zone: whatever it is, an item
// that is due today is due within a day.
const blockedReturns = 24 * time.Hour

// IsBlockedStep reports whether items at the step wait for someone other than
// their assignee.
func IsBlockedStep(stepID string) bool { return stepID == HumanActionBlockedStepID }

// BlockedUntil returns when an item at a blocked step needs its assignee again
// although it is still blocked: a day before it is due. It reports false when
// the item has no readable due_at, and so stays away until it is unblocked.
func BlockedUntil(fields json.RawMessage) (time.Time, bool) {
	return EntersDueWindow(fields, blockedReturns)
}
