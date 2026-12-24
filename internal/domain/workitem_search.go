// SPDX-License-Identifier: Apache-2.0
package domain

import "time"

// Work item search sort orders (WorkItemSearchFilter.Sort).
const (
	// SortUpdatedDesc orders by updated_at descending (the default).
	SortUpdatedDesc = "updated_desc"
	// SortPriorityDesc orders critical first, then high, normal, low.
	SortPriorityDesc = "priority_desc"
	// SortCreatedDesc orders by created_at descending.
	SortCreatedDesc = "created_desc"
	// SortDueAsc orders by fields.due_at ascending, items without one last.
	SortDueAsc = "due_asc"
)

// WorkItemSearchFilter selects work items for WorkItemStore.SearchWorkItems.
//
// An empty Query returns the items in Sort order. A non-empty Query matches
// case-insensitively and ranks an exact ID match first, then an ID prefix
// match, then a title substring match, then a description substring match; a
// Query without the "wi_" prefix also matches IDs as if it had one. Within a
// rank, items follow Sort. Ties are broken by ID ascending.
type WorkItemSearchFilter struct {
	// InstanceIDs restricts the search; it is required (empty matches nothing).
	InstanceIDs []string
	Query       string
	// Limit bounds the result; zero or less returns nothing unless
	// Unlimited is set.
	Limit int
	// Unlimited returns every match, ignoring Limit and Offset.
	Unlimited bool
	// Offset skips that many matches.
	Offset int

	// AssigneeIDs, when non-empty, keeps items assigned to one of them.
	// Unassigned keeps items assigned to nobody. When both are set, an item
	// matching either is kept.
	AssigneeIDs []string
	Unassigned  bool

	// Priorities, when non-empty, keeps items of one of these priorities.
	Priorities []string

	// Tags keeps items that have all of these (normalized) tags.
	Tags []string

	// FilterSteps restricts the items to those whose current step is one of
	// StepIDs (an empty StepIDs then matches nothing).
	FilterSteps bool
	StepIDs     []string

	// FilterAction keeps the items assigned to one of ActionAssigneeIDs or
	// whose current step is one of ActionStepIDs (both empty match nothing).
	FilterAction      bool
	ActionAssigneeIDs []string
	ActionStepIDs     []string

	// SubjectKind, when set, keeps items whose current step saved a gate
	// subject of this kind when they last entered it. SubjectAction keeps
	// those whose subject has all of these action inputs; inputs that are not
	// a SearchableAction match nothing.
	SubjectKind   string
	SubjectAction []SubjectActionInput

	// Sort is one of the Sort* constants; empty means SortUpdatedDesc.
	Sort string
}

// BlockingPair is a work item and one item blocking it.
type BlockingPair struct {
	BlockedID     string
	BlockedTitle  string
	BlockedStepID string

	BlockerID         string
	BlockerTitle      string
	BlockerStepID     string
	BlockerInstanceID string
}

// WorkItemStepCount is how many items of an instance are at a step.
type WorkItemStepCount struct {
	InstanceID string
	StepID     string
	Count      int
	// LastUpdatedAt is when an item at the step was last updated.
	LastUpdatedAt time.Time
}

// SubjectActionInput is one action input of a GateSubject.
type SubjectActionInput struct{ Key, Value string }
