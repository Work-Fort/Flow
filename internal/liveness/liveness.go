// SPDX-License-Identifier: Apache-2.0

// Package liveness tracks when Flow's timed background loops last ticked, so
// that health checks and metrics can tell a stuck loop from a quiet one.
package liveness

import (
	"cmp"
	"slices"
	"sync"
	"time"
)

// Names of Flow's timed background loops.
const (
	Schedules        = "schedules"
	RuleSchedules    = "rule-schedules"
	StaleSweep       = "stale-sweep"
	ModelIssues      = "model-issues"
	Advisories       = "advisories"
	GitHubEvents     = "github-events"
	GitHubSync       = "github-sync"
	WorkerReconciler = "worker-reconciler"
	WorkerLiveness   = "worker-liveness"
	LeaseRenewer     = "lease-renewer"
	AuditRetention   = "audit-retention"
	OIDCRefresh      = "oidc-refresh"
	PendingWakes     = "pending-wakes"
	PushWakes        = "push-wakes"
	MediaSweep       = "media-sweep"
)

const (
	// staleIntervals is how many intervals a loop may miss before it is stale.
	staleIntervals = 3
	// DefaultGrace is added to them for loops whose passes are short.
	DefaultGrace = time.Minute
)

// Loops is a registry of background loops. A nil *Loops ignores every call.
type Loops struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*loop
}

type loop struct {
	interval, grace time.Duration
	since, last     time.Time
}

// Loop is the state of one background loop.
type Loop struct {
	Name string
	// Interval is the loop's period; 0 means that it is switched off.
	Interval time.Duration
	// LastTick is zero until the first tick.
	LastTick time.Time
	// Age is the time since the last tick or, before the first one, since
	// the loop was added.
	Age time.Duration
	// Stale reports that a loop that is on has not ticked for too long.
	Stale bool
}

// New returns an empty registry.
func New() *Loops { return NewWithClock(time.Now) }

// NewWithClock is New with a clock, for tests.
func NewWithClock(now func() time.Time) *Loops {
	return &Loops{now: now, m: map[string]*loop{}}
}

// Add registers a loop that ticks every interval; an interval of 0 or less
// registers it as switched off. grace is how long one pass may take on top of
// the missed intervals before the loop counts as stale.
func (l *Loops) Add(name string, interval, grace time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.m[name] = &loop{interval: max(interval, 0), grace: grace, since: l.now()}
}

// Beat records that the loop made progress.
func (l *Loops) Beat(name string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if lp := l.m[name]; lp != nil {
		lp.last = l.now()
	}
}

// List returns the registered loops by name.
func (l *Loops) List() []Loop {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	out := make([]Loop, 0, len(l.m))
	for name, lp := range l.m {
		ref := lp.last
		if ref.IsZero() {
			ref = lp.since
		}
		age := max(now.Sub(ref), 0)
		out = append(out, Loop{
			Name: name, Interval: lp.interval, LastTick: lp.last, Age: age,
			Stale: lp.interval > 0 && age > staleIntervals*lp.interval+lp.grace,
		})
	}
	slices.SortFunc(out, func(a, b Loop) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
