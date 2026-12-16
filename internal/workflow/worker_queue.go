// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WorkerStateWaiting is the WorkerInfo state of a work item whose worker
// waits for a free VM slot.
const WorkerStateWaiting = "waiting_for_slot"

// WorkerStateWaitingProvider is the WorkerInfo state of a work item whose
// worker waits for the agent provider it has to use.
const WorkerStateWaitingProvider = "waiting_for_provider"

// spawnRetryDelays are the waits after each failed attempt to start a queued
// worker; the last one repeats. A finished teardown retries at once.
var spawnRetryDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

func spawnRetryDelay(attempts int) time.Duration {
	return spawnRetryDelays[min(max(attempts, 1), len(spawnRetryDelays))-1]
}

// spawnWake selects the queued starts to try before their retry time.
type spawnWake struct {
	all   bool
	nodes []string
}

// wakeNode wakes the starts waiting on node, or all when it is not known.
func wakeNode(node string) spawnWake {
	if node = normalizeNode(node); node != "" {
		return spawnWake{nodes: []string{node}}
	}
	return spawnWake{all: true}
}

func (w spawnWake) covers(q *domain.QueuedSpawn) bool {
	if w.all || (len(q.Nodes) == 0 && len(w.nodes) > 0) {
		return true
	}
	return slices.ContainsFunc(q.Nodes, func(n string) bool { return slices.Contains(w.nodes, n) })
}

func normalizeNode(node string) string { return strings.TrimRight(strings.TrimSpace(node), "/") }

// spawnOutcome is the result of one attempt to start a queued worker.
type spawnOutcome int

const (
	spawnDropped spawnOutcome = iota // no longer queued, or not attempted
	spawnStarted
	spawnWaiting // still no free slot
)

func priorityRank(p domain.Priority) int {
	switch p {
	case domain.PriorityCritical:
		return 0
	case domain.PriorityHigh:
		return 1
	}
	return 2
}

// mustWaitForSlot reports whether other starts already wait for a node this
// worker could use, so that a new start does not take a slot out of turn. Starts
// that wait for an agent provider do not count.
func (s *Service) mustWaitForSlot(ctx context.Context, spec domain.WorkerSpec) bool {
	queue, err := s.store.ListQueuedSpawns(ctx)
	if err != nil {
		log.Warn("list queued worker starts", "err", err)
		return false
	}
	node := normalizeNode(spec.NodeURL)
	return slices.ContainsFunc(queue, func(q *domain.QueuedSpawn) bool {
		return q.WaitingFor == domain.SpawnWaitSlot && (node == "" || len(q.Nodes) == 0 || slices.Contains(q.Nodes, node))
	})
}

// enqueueSpawn queues a worker start. cause is the capacity error of a first
// attempt, an unusableProviderError, or nil when the start was not attempted
// because others are waiting.
func (s *Service) enqueueSpawn(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, cause error) error {
	q, err := s.putQueuedSpawn(ctx, spec, cause)
	if err != nil {
		return err
	}
	s.spawnQueued(ctx, inst, q, transitionID, cause)
	return nil
}

// putQueuedSpawn stores a queued start. The caller reports it with spawnQueued.
func (s *Service) putQueuedSpawn(ctx context.Context, spec domain.WorkerSpec, cause error) (*domain.QueuedSpawn, error) {
	now := s.workers.now().UTC()
	q := &domain.QueuedSpawn{
		WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID, Token: rand.Text(),
		QueuedAt: now, NextRetryAt: now, KeepWorkspace: spec.KeepWorkspace,
	}
	if node := normalizeNode(spec.NodeURL); node != "" {
		q.Nodes = []string{node}
	}
	var unusable unusableProviderError
	if errors.As(cause, &unusable) {
		q.WaitingFor, q.LastError = unusable.waitsFor(), unusable.Error()
	} else if cause != nil {
		s.noteSpawnAttempt(q, cause)
	}
	q.Notified = cause != nil // spawnQueued posts it; a concurrent pass must not repeat it
	if err := s.store.PutQueuedSpawn(context.WithoutCancel(ctx), q); err != nil {
		return nil, err
	}
	return q, nil
}

// spawnQueued records a queued start and, with a cause, announces the wait.
func (s *Service) spawnQueued(ctx context.Context, inst *domain.WorkflowInstance, q *domain.QueuedSpawn, transitionID string, cause error) {
	ctx = context.WithoutCancel(ctx)
	payload := map[string]any{"work_item_id": q.WorkItemID, "transition_id": transitionID}
	if cause != nil {
		payload["error"] = q.LastError
	}
	log.Info("worker start queued", "work_item", q.WorkItemID, "waiting_for", cmp.Or(q.WaitingFor, "slot"), "nodes", q.Nodes)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnQueued, WorkflowID: q.InstanceID, Payload: mustMarshalJSON(payload)})
	if cause != nil {
		s.postWaitingNotice(ctx, q)
	}
}

// noteSpawnAttempt updates q after an attempt that may succeed later.
func (s *Service) noteSpawnAttempt(q *domain.QueuedSpawn, err error) {
	q.Attempts++
	q.LastError = err.Error()
	q.NextRetryAt = s.workers.now().UTC().Add(spawnRetryDelay(q.Attempts))
	var full *domain.WorkerCapacityError
	if errors.As(err, &full) && len(full.Nodes) > 0 {
		q.Nodes = nil
		for _, n := range full.Nodes {
			q.Nodes = append(q.Nodes, normalizeNode(n))
		}
	}
}

// notifyWaiting posts the waiting notice unless that was done. The flag is
// stored first, so a crash loses the notice rather than repeating it.
func (s *Service) notifyWaiting(ctx context.Context, q *domain.QueuedSpawn) {
	if q.Notified {
		return
	}
	cur, err := s.store.GetQueuedSpawn(ctx, q.WorkItemID)
	if err != nil || cur.Token != q.Token || cur.Notified {
		return
	}
	cur.Notified = true
	if err := s.store.UpdateQueuedSpawn(ctx, cur); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		return
	}
	q.Notified = true
	s.postWaitingNotice(ctx, q)
}

func (s *Service) postWaitingNotice(ctx context.Context, q *domain.QueuedSpawn) {
	item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, q.WorkItemID)
	if err != nil {
		return
	}
	channel := s.workerNotifyChannel(ctx, inst, cfg, item)
	switch q.WaitingFor {
	case domain.SpawnWaitProviderKey:
		kept := ""
		if q.KeepWorkspace {
			kept = " Its workspace is kept."
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it as soon as the key is replaced.%s\nReplace the key: in the app, or `flow providers update <name> --secret-file <file>` · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, kept, item.ID))
		return
	case domain.SpawnWaitProvider:
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it as soon as that provider is available.\nAdd a provider: `flow providers add` · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, item.ID))
		return
	}
	s.postWorkerMessage(ctx, inst, channel, item, nil, fmt.Sprintf(
		"⏳ Flow worker for %s is waiting for a free worker slot. Flow starts it automatically; no action is needed.\nStatus: `flow items worker inspect %s`",
		itemLabel(item), item.ID))
}

// dropQueuedSpawn forgets a queued start that is no longer wanted.
func (s *Service) dropQueuedSpawn(ctx context.Context, itemID string) {
	if err := s.store.DeleteQueuedSpawn(context.WithoutCancel(ctx), itemID); err != nil {
		log.Warn("queued worker start not removed", "work_item", itemID, "err", err)
	}
}

// retryQueuedSpawns tries the queued starts that are due or that wake covers.
// Only one pass runs at a time; calls made during a pass cause another one.
func (s *Service) retryQueuedSpawns(wake spawnWake) {
	w := s.workers
	w.mu.Lock()
	w.wake.all = w.wake.all || wake.all
	w.wake.nodes = append(w.wake.nodes, wake.nodes...)
	w.wakePending = true
	if w.draining {
		w.mu.Unlock()
		return
	}
	w.draining = true
	w.mu.Unlock()

	run := func() {
		for {
			w.mu.Lock()
			if !w.wakePending {
				w.draining = false
				w.mu.Unlock()
				return
			}
			next := w.wake
			w.wake, w.wakePending = spawnWake{}, false
			w.mu.Unlock()
			s.spawnQueuePass(context.Background(), next)
		}
	}
	if w.sync {
		run()
		return
	}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		run()
	}()
}

// spawnQueuePass goes through the queue in order. Once a start finds its nodes
// full, or is not due yet, later ones for the same nodes wait behind it. Starts
// without a usable agent provider are skipped and hold nobody back.
func (s *Service) spawnQueuePass(ctx context.Context, wake spawnWake) {
	queue, err := s.orderedSpawnQueue(ctx)
	if err != nil {
		log.Warn("list queued worker starts", "err", err)
		return
	}
	blocked := map[string]bool{}
	block := func(q *domain.QueuedSpawn) {
		for _, n := range q.Nodes {
			blocked[n] = true
		}
	}
	for _, q := range queue {
		if s.waitsForProvider(ctx, q, blocked) {
			continue
		}
		if len(q.Nodes) > 0 && !slices.ContainsFunc(q.Nodes, func(n string) bool { return !blocked[n] }) {
			s.notifyWaiting(ctx, q)
			continue
		}
		if !wake.covers(q) && q.NextRetryAt.After(s.workers.now()) {
			block(q)
			continue
		}
		// On the item's op queue, so it cannot overlap a stop or restart.
		done := make(chan spawnOutcome, 1)
		s.runWorkerOp(q.WorkItemID, func(ctx context.Context) { done <- s.attemptQueuedSpawn(ctx, q) })
		switch <-done {
		case spawnStarted: // there may be more free slots
			wake.nodes = append(wake.nodes, q.Nodes...)
		case spawnWaiting:
			block(q)
		}
	}
}

// waitsForProvider reports whether a queued start has no usable agent provider,
// and updates q when that has changed. blocked are the nodes that earlier starts
// wait for: one whose provider has arrived must not overtake those.
func (s *Service) waitsForProvider(ctx context.Context, q *domain.QueuedSpawn, blocked map[string]bool) bool {
	if !s.workersNeedProvider() && !q.WaitingFor.ForProvider() {
		return false
	}
	_, err := s.currentSpec(ctx, domain.WorkerSpec{WorkItemID: q.WorkItemID})
	var unusable unusableProviderError
	if errors.As(err, &unusable) {
		s.noteUnusableProvider(ctx, q, unusable)
		return true
	}
	if q.WaitingFor.ForProvider() {
		q.WaitingFor, q.LastError = domain.SpawnWaitSlot, ""
		if len(q.Nodes) == 0 {
			q.Nodes = slices.Sorted(maps.Keys(blocked))
		}
		if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
		}
	}
	return false // any other error is for attemptQueuedSpawn
}

// noteUnusableProvider makes q wait for a change of the agent providers.
func (s *Service) noteUnusableProvider(ctx context.Context, q *domain.QueuedSpawn, unusable unusableProviderError) {
	ctx = context.WithoutCancel(ctx)
	if q.WaitingFor != unusable.waitsFor() || q.LastError != unusable.Error() {
		if q.WaitingFor != unusable.waitsFor() && unusable.waitsFor() == domain.SpawnWaitProviderKey {
			q.Notified = false // an earlier notice did not ask for a new key
		}
		q.WaitingFor, q.LastError = unusable.waitsFor(), unusable.Error()
		// Due at any time: looking for the provider again is cheap.
		q.NextRetryAt = s.workers.now().UTC()
		if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
			return
		}
	}
	s.notifyWaiting(ctx, q)
}

// orderedSpawnQueue returns the queue with critical and then high priority
// items first, and oldest first within each group.
func (s *Service) orderedSpawnQueue(ctx context.Context) ([]*domain.QueuedSpawn, error) {
	queue, err := s.store.ListQueuedSpawns(ctx)
	if err != nil {
		return nil, err
	}
	rank := make(map[string]int, len(queue))
	for _, q := range queue {
		rank[q.WorkItemID] = priorityRank("")
		if item, err := s.store.GetWorkItem(ctx, q.WorkItemID); err == nil {
			rank[q.WorkItemID] = priorityRank(item.Priority)
		}
	}
	slices.SortStableFunc(queue, func(a, b *domain.QueuedSpawn) int {
		return cmp.Compare(rank[a.WorkItemID], rank[b.WorkItemID])
	})
	return queue, nil
}

// attemptQueuedSpawn makes one attempt to start a queued worker, with the
// instance's current config, unless the start is no longer wanted.
func (s *Service) attemptQueuedSpawn(ctx context.Context, q *domain.QueuedSpawn) spawnOutcome {
	cur, err := s.store.GetQueuedSpawn(ctx, q.WorkItemID)
	if err != nil || cur.Token != q.Token {
		return spawnDropped
	}
	*q = *cur // may have changed since the pass listed it
	item, inst, tmpl, cfg, ok, err := s.itemWorkerContext(ctx, q.WorkItemID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Warn("queued worker start: item lookup", "work_item", q.WorkItemID, "err", err)
		return spawnDropped // still stored; tried again on the next pass
	}
	if err == nil && ok {
		_, ok = workerStepKeys(tmpl, cfg)[item.CurrentStepID]
	}
	if err != nil || !ok {
		log.Info("queued worker start dropped; the item no longer needs a worker", "work_item", q.WorkItemID)
		s.dropQueuedSpawn(ctx, q.WorkItemID)
		return spawnDropped
	}

	base := s.workerSpec(cfg, inst, item, nil)
	base.KeepWorkspace = q.KeepWorkspace
	spec, err := s.currentSpec(ctx, base)
	var unusable unusableProviderError
	if errors.As(err, &unusable) { // changed since the pass looked
		s.noteUnusableProvider(ctx, q, unusable)
		return spawnDropped
	}
	if err != nil && !errors.Is(err, domain.ErrValidation) {
		log.Warn("queued worker start: agent provider lookup", "work_item", q.WorkItemID, "err", err)
		return spawnDropped // still stored; tried again on the next pass
	}
	var h domain.WorkerHandle
	var removeErr error
	if rec, terr := s.store.GetWorkerTeardown(ctx, q.WorkItemID); err == nil && terr == nil {
		if !rec.KeepWorkspace {
			return spawnDropped // newer than q, and about to drop it
		}
		// Otherwise its retry would remove the new worker.
		removeErr = s.attemptTeardown(ctx, inst, rec, "")
		err = removeErr
	}
	if err == nil {
		h, err = s.workers.launcher.SpawnWorker(ctx, spec)
	}
	switch {
	case err == nil:
		s.dropQueuedSpawn(ctx, q.WorkItemID)
		s.workerSpawned(ctx, inst, spec, "", h)
		return spawnStarted
	case errors.Is(err, domain.ErrWorkerCapacity), removeErr != nil,
		// A short outage must not cost the item its saved work.
		q.KeepWorkspace && errors.Is(err, domain.ErrRuntimeUnavailable),
		// A node that was full and is now unreachable (e.g. restarting with
		// a higher limit) must not cost the item its place.
		q.Attempts > 0 && errors.Is(err, domain.ErrRuntimeUnavailable):
		s.noteSpawnAttempt(q, err)
		log.Debug("queued worker still waiting", "work_item", q.WorkItemID, "attempt", q.Attempts, "next_retry_at", q.NextRetryAt, "err", err)
		storeCtx := context.WithoutCancel(ctx)
		if uerr := s.store.UpdateQueuedSpawn(storeCtx, q); uerr != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", uerr)
		}
		s.notifyWaiting(storeCtx, q)
		return spawnWaiting
	default:
		s.dropQueuedSpawn(ctx, q.WorkItemID)
		s.spawnFailed(ctx, inst, spec, "", err)
		return spawnDropped
	}
}
