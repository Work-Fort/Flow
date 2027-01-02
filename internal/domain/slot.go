// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"strings"
)

// slotPrefix starts the stand-in for something that only this fort can name. No ID,
// role, agent or channel has a ":" there.
const slotPrefix = "slot:"

// ErrSlotEmpty refuses what needs a slot that nobody has filled. It is never read as
// "anyone".
var ErrSlotEmpty = fmt.Errorf("%w: the template's role is not chosen yet", ErrPermissionDenied)

// SlotRef is what a template imported from a catalog has instead of the role, agent,
// channel or job that someone here still has to choose.
func SlotRef(key string) string { return slotPrefix + key }

// IsSlotRef reports whether s stands for an empty slot.
func IsSlotRef(s string) bool { return strings.HasPrefix(strings.TrimSpace(s), slotPrefix) }

// SlotKey returns the key of the slot that s stands for.
func SlotKey(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), slotPrefix) }

// RequireFilled refuses, with ErrSlotEmpty, a role that is an empty slot.
func RequireFilled(role string) error {
	if IsSlotRef(role) {
		return fmt.Errorf("%w (%s)", ErrSlotEmpty, SlotKey(role))
	}
	return nil
}
