// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"fmt"
	"strings"
)

// InstanceMove moves an instance to another team, project or both. The From
// fields are what the caller read and was authorized for: the store refuses
// the move with ErrStaleWrite when the instance is somewhere else by then.
type InstanceMove struct {
	FromTeamID    string
	FromProjectID string
	TeamID        string
	ProjectID     string // empty: no project
}

// MoveBlocker is an open item in a milestone that would not accept it after
// the move.
type MoveBlocker struct {
	ItemID       string
	MilestoneID  string
	MilestoneKey string
}

func (b MoveBlocker) String() string {
	return fmt.Sprintf("%s (milestone %s)", b.ItemID, b.MilestoneKey)
}

// maxBlockersInMessage limits the items that MoveBlockedError.Error names.
const maxBlockersInMessage = 20

// MoveBlockedError refuses a move because of open items in milestones of the
// old team or project. It is an ErrInvalidState.
type MoveBlockedError struct {
	InstanceID string
	Items      []MoveBlocker
}

func (e *MoveBlockedError) Unwrap() error { return ErrInvalidState }

// Summary is the message without the items.
func (e *MoveBlockedError) Summary() string {
	return fmt.Sprintf("%v: cannot move instance %s: %d open item(s) are in milestones of its old team or project; take them out of those milestones first",
		ErrInvalidState, e.InstanceID, len(e.Items))
}

func (e *MoveBlockedError) Error() string {
	var names []string
	for i, b := range e.Items {
		if i == maxBlockersInMessage {
			names = append(names, fmt.Sprintf("and %d more", len(e.Items)-i))
			break
		}
		names = append(names, b.String())
	}
	return e.Summary() + ": " + strings.Join(names, ", ")
}
