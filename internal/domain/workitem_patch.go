// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

// TimestampPrecision is the precision at which updated_at values are
// persisted and compared. Postgres TIMESTAMPTZ stores microseconds, so
// both stores truncate to it to keep optimistic-concurrency checks
// consistent across backends.
const TimestampPrecision = time.Microsecond

// NormalizeTimestamp returns t in UTC truncated to TimestampPrecision.
func NormalizeTimestamp(t time.Time) time.Time {
	return t.UTC().Truncate(TimestampPrecision)
}

// SameTimestamp reports whether a and b are equal at TimestampPrecision.
func SameTimestamp(a, b time.Time) bool {
	return NormalizeTimestamp(a).Equal(NormalizeTimestamp(b))
}

// NextUpdatedAt returns the updated_at to write over a row whose current
// value is prev: now, bumped past prev if the clock has not advanced so
// every successful write changes updated_at.
func NextUpdatedAt(prev time.Time) time.Time {
	now := NormalizeTimestamp(time.Now())
	if floor := NormalizeTimestamp(prev).Add(TimestampPrecision); now.Before(floor) {
		return floor
	}
	return now
}

// ValidPriority reports whether p is one of the known priorities.
func ValidPriority(p Priority) bool {
	switch p {
	case PriorityCritical, PriorityHigh, PriorityNormal, PriorityLow:
		return true
	}
	return false
}

// IsJSONObject reports whether raw is a JSON object.
func IsJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var m map[string]json.RawMessage
	return json.Unmarshal(trimmed, &m) == nil
}

// IsJSONNull reports whether raw is the JSON literal null.
func IsJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// WorkItemPatch is a partial update to a work item. Nil fields are left
// unchanged.
type WorkItemPatch struct {
	Title           *string
	Description     *string
	AssignedAgentID *string
	Priority        *Priority
	// Fields, when non-nil, replaces the whole fields object.
	Fields json.RawMessage
	// FieldsPatch, when non-nil, is merged per key onto the existing
	// fields; a JSON null value deletes the key. Mutually exclusive
	// with Fields.
	FieldsPatch map[string]json.RawMessage
	// ApprovedCommit sets the commit Flow may merge. Never fill it from a
	// client's item update: that would let a worker approve its own commit.
	ApprovedCommit *string
	// ExpectedUpdatedAt, when set, must equal the stored updated_at or
	// the patch fails with ErrStaleWrite.
	ExpectedUpdatedAt *time.Time
	// CurrentStepID moves the item to that step. Workflow code only: never
	// fill it from a client's item update, which must go through a
	// transition.
	CurrentStepID *string
	// ExpectedStepID, when set, must equal the stored current_step_id or
	// the patch fails with ErrStaleWrite. With CurrentStepID it makes a
	// step move a compare-and-swap, so two concurrent moves from the same
	// step cannot both apply.
	ExpectedStepID *string
	// GateSubject is saved in the same transaction as the move to its step.
	// Workflow code only.
	GateSubject *GateSubject
	// ExpectedSubjectID, when set, must be the ID of the subject saved last
	// for the item's stored step, or the patch fails with ErrStaleWrite: the
	// item left the gate and came back meanwhile.
	ExpectedSubjectID *string
	// Placement, when non-empty, moves the item between milestones and
	// buckets and within its group in the same transaction as the other
	// fields: a placement error rolls the whole patch back.
	Placement *WorkItemPlacement
	// DependsOn and RemoveDependsOn add and remove blocked_by links to other
	// items in the same transaction. An item that can't be linked, or a link
	// to remove that is not there, fails the patch with ErrValidation.
	DependsOn       []string
	RemoveDependsOn []string
	// Tags, when non-nil, replaces all tags. AddTags and RemoveTags change
	// single ones; removing a tag the item doesn't have does nothing.
	Tags       *[]string
	AddTags    []string
	RemoveTags []string
}

// Validate checks the patch for values that can never be applied.
func (p *WorkItemPatch) Validate() error {
	if p.Title != nil && strings.TrimSpace(*p.Title) == "" {
		return fmt.Errorf("%w: title must not be empty", ErrValidation)
	}
	if p.Priority != nil && !ValidPriority(*p.Priority) {
		return fmt.Errorf("%w: priority %q must be one of critical, high, normal, low", ErrValidation, *p.Priority)
	}
	if p.Fields != nil && p.FieldsPatch != nil {
		return fmt.Errorf("%w: fields and fields_patch are mutually exclusive", ErrValidation)
	}
	for _, id := range p.DependsOn {
		if slices.Contains(p.RemoveDependsOn, id) {
			return fmt.Errorf("%w: dependency %s is both added and removed", ErrValidation, id)
		}
	}
	if err := p.validateTags(); err != nil {
		return err
	}
	return p.Placement.Validate()
}

// Apply validates p and applies it to w in place. It does not check
// ExpectedUpdatedAt or touch UpdatedAt; stores do that atomically.
func (p *WorkItemPatch) Apply(w *WorkItem) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Title != nil {
		w.Title = *p.Title
	}
	if p.Description != nil {
		w.Description = *p.Description
	}
	if p.AssignedAgentID != nil {
		w.AssignedAgentID = *p.AssignedAgentID
	}
	if p.Priority != nil {
		w.Priority = *p.Priority
	}
	if p.Fields != nil {
		w.Fields = p.Fields
	}
	if p.FieldsPatch != nil {
		merged, err := MergeFields(w.Fields, p.FieldsPatch)
		if err != nil {
			return err
		}
		w.Fields = merged
	}
	if p.changesTags() {
		tags, err := p.tagsOver(w.Tags)
		if err != nil {
			return err
		}
		w.Tags = tags
	}
	if p.ApprovedCommit != nil {
		w.ApprovedCommit = *p.ApprovedCommit
	}
	if p.CurrentStepID != nil {
		w.CurrentStepID = *p.CurrentStepID
	}
	return nil
}

// MergeFields merges patch onto the JSON object existing. A JSON null
// value in patch deletes that key; other keys are left untouched.
func MergeFields(existing json.RawMessage, patch map[string]json.RawMessage) (json.RawMessage, error) {
	current := map[string]json.RawMessage{}
	if trimmed := bytes.TrimSpace(existing); len(trimmed) > 0 && !IsJSONNull(trimmed) {
		if err := json.Unmarshal(trimmed, &current); err != nil {
			return nil, fmt.Errorf("%w: existing fields are not a JSON object", ErrValidation)
		}
		if current == nil {
			current = map[string]json.RawMessage{}
		}
	}
	for k, v := range patch {
		if v == nil || IsJSONNull(v) {
			delete(current, k)
			continue
		}
		current[k] = v
	}
	out, err := json.Marshal(current)
	if err != nil {
		return nil, fmt.Errorf("%w: fields_patch: %v", ErrValidation, err)
	}
	return out, nil
}
