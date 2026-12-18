// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// StepTimedWake arms a one-shot schedule that wakes an agent about a work
// item at the time held in one of the item's fields.
type StepTimedWake struct {
	// AtField is the work item field holding the wake time: RFC 3339, or a
	// date (YYYY-MM-DD) when DefaultTimeUTC is set.
	AtField string `json:"at_field"`
	// DefaultTimeUTC (HH:MM) is the time of day, in UTC, a bare date
	// resolves to. Without it bare dates are refused.
	DefaultTimeUTC string `json:"default_time_utc,omitempty"`
	// AgentID is the agent to wake; empty is the item's assignee.
	AgentID string `json:"agent_id,omitempty"`
	// Prompt is the wake's prompt; it may use {{work_item_id}} and
	// {{item.title}}. Empty is a default prompt.
	Prompt string `json:"prompt,omitempty"`
	// OnlyInStep (default true) cancels the wake when the item leaves the
	// step.
	OnlyInStep *bool `json:"only_in_step,omitempty"`
}

var hhmm = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// BindsStep reports whether the wake is limited to its step.
func (t *StepTimedWake) BindsStep() bool { return t.OnlyInStep == nil || *t.OnlyInStep }

// Validate checks the configuration of t.
func (t *StepTimedWake) Validate() error {
	t.AtField = strings.TrimSpace(t.AtField)
	t.DefaultTimeUTC = strings.TrimSpace(t.DefaultTimeUTC)
	t.AgentID = strings.TrimSpace(t.AgentID)
	if t.AtField == "" {
		return fmt.Errorf("%w: timed_wake.at_field is required", ErrValidation)
	}
	if t.DefaultTimeUTC != "" && !hhmm.MatchString(t.DefaultTimeUTC) {
		return fmt.Errorf("%w: timed_wake.default_time_utc must be HH:MM (24 h, UTC), got %q", ErrValidation, t.DefaultTimeUTC)
	}
	return nil
}

// DefaultTimedWakePrompt is the prompt of a timed wake without one.
const DefaultTimedWakePrompt = "Timed wake for Flow work item {{work_item_id}} ({{item.title}}): it is due now."

// ResolveAt reads the wake time from fields (the item's JSON object). It
// returns nil when the field is missing, null or empty, and an ErrValidation
// error when it is set but not a valid time.
func (t *StepTimedWake) ResolveAt(fields json.RawMessage) (*time.Time, error) {
	if len(fields) == 0 || IsJSONNull(fields) {
		return nil, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(fields, &m); err != nil {
		return nil, fmt.Errorf("%w: work item fields are not a JSON object", ErrValidation)
	}
	raw, ok := m[t.AtField]
	if !ok || IsJSONNull(raw) {
		return nil, nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("%w: field %q must be a string holding an RFC 3339 time", ErrValidation, t.AtField)
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, nil
	}
	if at, err := time.Parse(time.RFC3339, v); err == nil {
		at = NormalizeTimestamp(at)
		return &at, nil
	}
	if d, err := time.Parse(time.DateOnly, v); err == nil {
		if t.DefaultTimeUTC == "" {
			return nil, fmt.Errorf("%w: field %q is a date without a time (%q); give an RFC 3339 time, or set default_time_utc on the step's timed_wake", ErrValidation, t.AtField, v)
		}
		at, err := time.Parse(time.RFC3339, d.Format(time.DateOnly)+"T"+t.DefaultTimeUTC+":00Z")
		if err != nil {
			return nil, fmt.Errorf("%w: timed_wake.default_time_utc: %v", ErrValidation, err)
		}
		at = NormalizeTimestamp(at)
		return &at, nil
	}
	return nil, fmt.Errorf("%w: field %q is not an RFC 3339 time or a YYYY-MM-DD date: %q", ErrValidation, t.AtField, v)
}
