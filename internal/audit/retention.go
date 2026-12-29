// SPDX-License-Identifier: Apache-2.0
package audit

import (
	"context"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

const (
	defaultRetentionInterval = time.Hour
	// firstPruneDelay keeps the first pass out of the daemon's start, when many
	// loops write at once, and apart from the first passes of other cleanups.
	firstPruneDelay = 2 * time.Minute
)

// RetentionConfig configures a RetentionPruner.
type RetentionConfig struct {
	Projects domain.ProjectStore    // required
	Audit    domain.AuditEventStore // required
	Interval time.Duration          // default 1h; ignored when Tick != nil
	Now      func() time.Time       // optional, defaults to time.Now
	Tick     <-chan time.Time       // optional, for deterministic tests
	Loops    *liveness.Loops        // optional, tracks the ticks
}

// RetentionPruner periodically enforces each project's RetentionDays window on
// the Flow SQL audit_events table.
type RetentionPruner struct {
	projects domain.ProjectStore
	audit    domain.AuditEventStore
	interval time.Duration
	now      func() time.Time
	tick     <-chan time.Time
	loops    *liveness.Loops

	mu    sync.Mutex
	cond  *sync.Cond
	ticks uint64
}

// NewRetentionPruner constructs a RetentionPruner.
func NewRetentionPruner(cfg RetentionConfig) *RetentionPruner {
	if cfg.Projects == nil {
		panic("audit retention: Projects is required")
	}
	if cfg.Audit == nil {
		panic("audit retention: Audit is required")
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = defaultRetentionInterval
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	p := &RetentionPruner{
		projects: cfg.Projects,
		audit:    cfg.Audit,
		interval: interval,
		now:      nowFn,
		tick:     cfg.Tick,
		loops:    cfg.Loops,
	}
	p.cond = sync.NewCond(&p.mu)
	return p
}

// PruneOnce sweeps every project with RetentionDays > 0 and deletes audit events
// older than RetentionDays * 24h. Returns total rows deleted.
func (p *RetentionPruner) PruneOnce(ctx context.Context) (int64, error) {
	projects, err := p.projects.ListProjects(ctx)
	if err != nil {
		return 0, err
	}

	now := p.now().UTC()
	var total int64
	for _, prj := range projects {
		if prj.RetentionDays == nil || *prj.RetentionDays <= 0 {
			continue
		}
		cutoff := now.Add(-time.Duration(*prj.RetentionDays) * 24 * time.Hour)
		if prj.Name != "" {
			n, err := p.audit.PruneAuditEvents(ctx, prj.Name, cutoff)
			if err != nil {
				return total, err
			}
			total += n
		}
		if prj.ID != "" && prj.ID != prj.Name {
			n, err := p.audit.PruneAuditEvents(ctx, prj.ID, cutoff)
			if err != nil {
				return total, err
			}
			total += n
		}
	}
	return total, nil
}

// Run runs a first prune pass after firstPruneDelay, or after the interval if
// that is shorter, and continues on each interval until ctx is cancelled. With
// Tick set it runs a pass on each manual test tick only.
func (p *RetentionPruner) Run(ctx context.Context) {
	p.loops.Add(liveness.AuditRetention, p.interval, 10*time.Minute)
	tickCh := p.tick
	if tickCh == nil {
		first := time.NewTimer(min(p.interval, firstPruneDelay))
		defer first.Stop()
		select {
		case <-ctx.Done():
			return
		case <-first.C:
		}
		p.runPass(ctx)
		t := time.NewTicker(p.interval)
		defer t.Stop()
		tickCh = t.C
	}
	for {
		select {
		case <-ctx.Done():
			log.Debug("audit retention pruner: shutting down")
			return
		case <-tickCh:
			p.runPass(ctx)
		}
	}
}

func (p *RetentionPruner) runPass(ctx context.Context) {
	n, err := p.PruneOnce(ctx)
	if err != nil {
		if ctx.Err() == nil {
			log.Warn("audit retention prune failed", "err", err)
		}
	} else if n > 0 {
		log.Info("pruned expired audit events", "deleted", n)
	}
	p.loops.Beat(liveness.AuditRetention)
	p.mu.Lock()
	p.ticks++
	p.cond.Broadcast()
	p.mu.Unlock()
}

// CurrentTicks returns the count of completed prune passes.
func (p *RetentionPruner) CurrentTicks() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ticks
}

// WaitForTick blocks until CurrentTicks reaches at least target.
func (p *RetentionPruner) WaitForTick(target uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.ticks < target {
		p.cond.Wait()
	}
}
