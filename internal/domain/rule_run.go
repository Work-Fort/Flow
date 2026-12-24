// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// Rule run states.
const (
	RuleRunPending   = "pending"
	RuleRunSucceeded = "succeeded"
	RuleRunFailed    = "failed"
)

// RuleRun is the run of one instance rule for one trigger event. Its key
// (instance, rule, event) makes the run happen at most once.
type RuleRun struct {
	// ID names the run in the API. The store sets it when the run is claimed.
	ID         string
	InstanceID string
	RuleKey    string
	EventID    string
	Trigger    string
	// Status is RuleRunPending until the run succeeded or failed.
	Status   string
	Attempts int
	// Error is the short reason of a failed run.
	Error string
	// Warnings are what went wrong in a run that succeeded all the same.
	Warnings []string
	// Retries is how often the run was started again by hand.
	Retries int
	// Depth is the run's place in a chain of rules: 1 for a run caused by
	// an outside event, n+1 for one caused by a depth-n run's actions.
	Depth int
	// ItemIDs are the work items the run created.
	ItemIDs []string
	// State is what a retry needs; nil for runs from before Flow saved it.
	State     *RuleRunState
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Retryable reports whether the run may be started again by hand: it failed, or
// succeeded with warnings.
func (r *RuleRun) Retryable() bool {
	return r.Status == RuleRunFailed || (r.Status == RuleRunSucceeded && len(r.Warnings) > 0)
}

// RuleRunState is the event of a run and what the run already did.
type RuleRunState struct {
	// Fields are the event's fields.
	Fields json.RawMessage `json:"fields,omitempty"`
	// ItemID is the event's source work item, if any.
	ItemID string `json:"item_id,omitempty"`
	// WIP (instance.idle, item.created) and Ready (instance.idle) are the
	// event's wip and ready.
	WIP   int             `json:"wip,omitempty"`
	Ready json.RawMessage `json:"ready,omitempty"`
	// Chain is RuleOrigin.Chain of the run.
	Chain []string `json:"chain,omitempty"`
	// Done are the actions a retry leaves out.
	Done []RuleRunAction `json:"done,omitempty"`
}

// RuleRunAction is an action a run is finished with.
type RuleRunAction struct {
	// Index is its place in the rule's actions.
	Index  int        `json:"index"`
	Action RuleAction `json:"action"`
	// CreatedID is the item "created" stands for after the action.
	CreatedID string `json:"created_id,omitempty"`
}

// RuleCooldown is the cooldown a rule run is claimed under.
type RuleCooldown struct {
	// Subject is what the cooldown counts per: a work item ID, or "".
	Subject string
	// Now is when the rule fires.
	Now time.Time
	// Period is the least time between two runs for the subject.
	Period time.Duration
}

// RuleRunStore records rule runs. Migration 031 carried the release hook
// deliveries over as runs of the release_hook rule.
type RuleRunStore interface {
	// ClaimRuleRun records r as pending and returns true, or returns false
	// and changes nothing when a run of the same rule of the same instance
	// for the same event is already recorded, whatever its state. With a
	// cooldown (cd not nil) it also returns false and changes nothing when
	// the rule last fired for cd.Subject less than cd.Period before cd.Now,
	// and otherwise records, together with the run, that it fires at
	// cd.Now.
	ClaimRuleRun(ctx context.Context, r *RuleRun, cd *RuleCooldown) (bool, error)
	// FinishRuleRun saves the status, attempts, error, warnings, items and
	// state of r.
	FinishRuleRun(ctx context.Context, r *RuleRun) error
	// GetRuleRun returns ErrNotFound when none is recorded.
	GetRuleRun(ctx context.Context, instanceID, ruleKey, eventID string) (*RuleRun, error)
	// GetRuleRunByID returns the run of an instance with an ID, or ErrNotFound.
	GetRuleRunByID(ctx context.Context, instanceID, id string) (*RuleRun, error)
	// RestartRuleRun makes r, as read from the store, pending again and counts
	// the retry. It returns false and changes nothing when the run changed
	// since it was read, so of concurrent retries only one starts.
	RestartRuleRun(ctx context.Context, r *RuleRun) (bool, error)
	// ListRuleRuns returns an instance's most recent runs, newest first.
	ListRuleRuns(ctx context.Context, instanceID string, limit int) ([]*RuleRun, error)
}

// RuleOrigin identifies the rule run whose actions caused an event. Events
// carry it in their context, so a rule never fires on events caused by
// itself, and chains stay within MaxRuleChainDepth.
type RuleOrigin struct {
	// RunID names the run: instance, rule and event.
	RunID string
	// Depth is the run's depth (see RuleRun.Depth).
	Depth int
	// Chain lists the rules of the chain so far, as "instance/rule".
	Chain []string
}

// Caused reports whether rule (as "instance/rule") is part of the chain.
func (o *RuleOrigin) Caused(rule string) bool {
	return o != nil && slices.Contains(o.Chain, rule)
}

type ruleOriginKey struct{}

// WithRuleOrigin returns ctx carrying o.
func WithRuleOrigin(ctx context.Context, o *RuleOrigin) context.Context {
	return context.WithValue(ctx, ruleOriginKey{}, o)
}

// RuleOriginFrom returns the rule origin of ctx, or nil for events no rule
// caused.
func RuleOriginFrom(ctx context.Context) *RuleOrigin {
	o, _ := ctx.Value(ruleOriginKey{}).(*RuleOrigin)
	return o
}
