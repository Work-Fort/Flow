// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// The sweep at daemon start: with auto_start "unblocked", a start is lost when
// Flow stops just as the last blocker of an item is done. So each instance in
// that mode is searched once for items whose blockers are all done and that
// nobody tried to start since, and those are started like any unblocked item.

// defaultUnblockedSweepLimit is how many items of an instance one sweep may start.
const defaultUnblockedSweepLimit = 10

func (c runtimeInstanceConfig) unblockedSweepLimit() int {
	if c.UnblockedSweepLimit == nil {
		return defaultUnblockedSweepLimit
	}
	return *c.UnblockedSweepLimit
}

// sweepUnblocked sweeps the instance in the background. It does nothing for
// instances without auto_start "unblocked". When Flow stops, the sweep ends
// after the current item; the next daemon start finds the rest.
//
// With an itemID only that item is looked at, and only in the first step: its
// assignee changed, and it may have been passed over for a person.
func (s *Service) sweepUnblocked(ctx context.Context, instID, itemID string) {
	if s.cannotStartWorkers() {
		return
	}
	inst, err := s.store.GetInstance(ctx, instID)
	if err != nil {
		log.Warn("unblocked items not swept", "instance", instID, "err", err)
		return
	}
	cfg, ok := runtimeConfig(inst)
	if !ok || cfg.AutoStart != autoStartUnblocked {
		return
	}
	s.autoStart.wg.Go(func() {
		items, err := s.lostStarts(ctx, inst, cfg, itemID)
		if err != nil {
			log.Warn("unblocked items not swept", "instance", inst.ID, "err", err)
			return
		}
		limit, tried := cfg.unblockedSweepLimit(), 0
		for i, u := range items {
			if ctx.Err() != nil {
				return
			}
			if tried >= limit {
				s.reportSweepLimit(ctx, inst, cfg, limit, items[i:])
				return
			}
			if s.startUnblockedItem(context.WithoutCancel(ctx), u) {
				tried++
			}
		}
	})
}

// lostStarts returns the items of the instance to start or resume, in the order
// of the spawn queue: ready in the first step, or in a worker step without a
// worker, with blockers that are all done and no start tried since. With an
// itemID it returns at most that item, if it is in the first step.
func (s *Service) lostStarts(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, itemID string) ([]unblockedItem, error) {
	ctx, cancel := context.WithTimeout(ctx, autoStartTimeout)
	defer cancel()
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, err
	}
	items, err := s.readyItems(ctx, tmpl, inst)
	if err != nil {
		return nil, err
	}
	workerSteps := workerStepKeys(tmpl, cfg)
	if itemID != "" {
		items = slices.DeleteFunc(items, func(w *domain.WorkItem) bool { return w.ID != itemID })
	} else {
		all, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return nil, err
		}
		for _, w := range all {
			if _, parked := workerSteps[w.CurrentStepID]; parked && !waitingOnHuman(w) {
				items = append(items, w)
			}
		}
	}
	g, err := s.store.GetBlockGraph(ctx)
	if err != nil {
		return nil, err
	}
	items = slices.DeleteFunc(items, func(w *domain.WorkItem) bool { return len(g.Blockers[w.ID]) == 0 || needsNoWorker(w) })
	if len(items) == 0 {
		return nil, nil
	}
	tried, err := s.lastStartTries(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	f := &itemFinality{s: s}
	var out []unblockedItem
	for _, w := range items {
		u, at, err := s.unblockedSince(ctx, g, f, w)
		if err != nil {
			return nil, err
		}
		if u == nil {
			continue
		}
		hist, err := s.store.GetTransitionHistory(ctx, w.ID)
		if err != nil {
			return nil, err
		}
		if t, ok := tried[w.ID]; ok && !t.Before(at) ||
			slices.ContainsFunc(hist, func(h *domain.TransitionHistory) bool { return !h.Timestamp.Before(at) }) {
			continue // not lost: it was started, refused, stopped or moved since
		}
		if _, parked := workerSteps[w.CurrentStepID]; parked {
			// On an error startUnblockedItem tells people why it can't start.
			if has, err := s.hasWorker(ctx, cfg, w); err == nil && has {
				continue
			}
		}
		u.inst, u.cfg, u.sweep = inst, cfg, itemID == ""
		out = append(out, *u)
	}
	sortUnblocked(out)
	return out, nil
}

// unblockedSince returns the item with its blockers, and when the last of them
// was done. It returns nil when one is open or none exists any more.
func (s *Service) unblockedSince(ctx context.Context, g *domain.BlockGraph, f *itemFinality, w *domain.WorkItem) (*unblockedItem, time.Time, error) {
	var last *domain.WorkItem
	var at time.Time
	for _, id := range g.Blockers[w.ID] {
		done, b, err := f.blockerDone(ctx, g, w.ID, id)
		if err != nil || !done {
			return nil, at, err
		}
		if b == nil {
			continue // deleted
		}
		hist, err := s.store.GetTransitionHistory(ctx, b.ID)
		if err != nil {
			return nil, at, err
		}
		var t time.Time
		for _, h := range hist {
			if h.ToStepID == b.CurrentStepID && h.Timestamp.After(t) {
				t = h.Timestamp
			}
		}
		if last == nil || t.After(at) {
			last, at = b, t
		}
	}
	if last == nil {
		return nil, at, nil
	}
	blockers := []string{last.ID}
	for _, id := range g.Blockers[w.ID] {
		if id != last.ID {
			blockers = append(blockers, id)
		}
	}
	return &unblockedItem{item: w, done: last, blockers: blockers}, at, nil
}

// lastStartTries returns when a start of each item of the instance was last
// tried, or its worker was stopped by a person, by item ID.
func (s *Service) lastStartTries(ctx context.Context, instID string) (map[string]time.Time, error) {
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: instID})
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, e := range events {
		switch e.Type {
		case domain.AuditEventWorkItemAutoStarted, domain.AuditEventWorkerSpawned, domain.AuditEventWorkerSpawnFailed,
			domain.AuditEventWorkerSpawnQueued, domain.AuditEventWorkerRestarted, domain.AuditEventWorkerStopped:
		default:
			continue
		}
		var p eventPayload
		if json.Unmarshal(e.Payload, &p) == nil && e.OccurredAt.After(out[p.WorkItemID]) {
			out[p.WorkItemID] = e.OccurredAt
		}
	}
	return out, nil
}

// reportSweepLimit posts how many items the sweep left.
func (s *Service) reportSweepLimit(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, limit int, left []unblockedItem) {
	log.Warn("unblocked sweep limit reached", "instance", inst.ID, "limit", limit, "left", len(left))
	next := left[0].item
	s.postWorkerMessage(ctx, inst, s.workerNotifyChannel(ctx, inst, cfg, next), next, notifyMentions(inst, next),
		fmt.Sprintf("⏸️ %d more unblocked item(s) not started, next is %s: Flow starts at most %d when it starts (`unblocked_sweep_limit`). "+
			"The rest wait for the next start of Flow, or start them by hand.", len(left), itemLabel(next), limit))
}
