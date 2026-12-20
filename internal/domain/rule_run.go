// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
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
	InstanceID string
	RuleKey    string
	EventID    string
	Trigger    string
	// Status is RuleRunPending until the run succeeded or failed.
	Status   string
	Attempts int
	// Error is the short reason of a failed run.
	Error string
	// Depth is the run's place in a chain of rules: 1 for a run caused by
	// an outside event, n+1 for one caused by a depth-n run's actions.
	Depth int
	// ItemIDs are the work items the run created.
	ItemIDs   []string
	CreatedAt time.Time
	UpdatedAt time.Time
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
	// FinishRuleRun saves the status, attempts, error and items of r.
	FinishRuleRun(ctx context.Context, r *RuleRun) error
	// GetRuleRun returns ErrNotFound when none is recorded.
	GetRuleRun(ctx context.Context, instanceID, ruleKey, eventID string) (*RuleRun, error)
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
