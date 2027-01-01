// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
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

// WorkerStateWaitingSignIn is the WorkerInfo state of a work item whose worker
// waits for someone to sign in to its sign-in provider, which it never swaps
// for another one, or to an account from Hive that it could use.
const WorkerStateWaitingSignIn = "waiting_for_sign_in"

// WorkerStateStartPending is the WorkerInfo state of a work item whose worker
// start is running, or was running when Flow stopped and is run again.
const WorkerStateStartPending = "start_pending"

// WorkerStateWaitingRuntime is the WorkerInfo state of a work item whose worker
// waits until the runtime (Nexus) can be reached.
const WorkerStateWaitingRuntime = "waiting_for_runtime"

// runtimeDownLimit is how long a start is tried again while the runtime cannot
// be reached. The first attempt after that ends it as failed.
const runtimeDownLimit = 30 * time.Minute

// runtimeDownError is the cause of a wait for the runtime. ErrRuntimeUnavailable
// alone does not tell, since Hive's outages are reported with it too.
type runtimeDownError struct{ err error }

func (e *runtimeDownError) Error() string { return e.err.Error() }
func (e *runtimeDownError) Unwrap() error { return e.err }

// runtimeName is what notices call the worker runtime.
func (s *Service) runtimeName() string {
	if s.agentProviderConfig() != nil { // local mode
		return "Container engine"
	}
	return "Nexus"
}

// DefaultWorkerStartNoticeAfter is how long a start that waits for nothing may
// take before Flow posts a notice in the item's notify channel.
const DefaultWorkerStartNoticeAfter = 5 * time.Minute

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

// wakeNodes wakes the starts that can use one of nodes, or all when they are not
// known.
func wakeNodes(nodes []string) spawnWake {
	var w spawnWake
	for _, n := range nodes {
		if n = normalizeNode(n); n != "" {
			w.nodes = append(w.nodes, n)
		}
	}
	w.all = len(w.nodes) == 0
	return w
}

// covers reports whether w wakes q, which can also start on the nodes others.
func (w spawnWake) covers(q *domain.QueuedSpawn, others []string) bool {
	if w.all || (len(q.Nodes) == 0 && len(w.nodes) > 0) {
		return true
	}
	woken := func(n string) bool { return slices.Contains(w.nodes, n) }
	return slices.ContainsFunc(q.Nodes, woken) || slices.ContainsFunc(others, woken)
}

func normalizeNode(node string) string { return domain.NormalizeNexusURL(node) }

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

// AgentWakes are the wakes of sleeping agents that go before worker starts
// (pendingwakes.Queue).
type AgentWakes interface {
	// RetryForRoom tries the wakes that wait for room again.
	RetryForRoom(ctx context.Context)
	// Holding returns the agents whose wakes hold back new workers.
	Holding(ctx context.Context) []string
}

// WithAgentWakes makes worker starts wait for the wakes that wait for room. It
// must be set before anything starts workers. Returns s for chaining.
func (s *Service) WithAgentWakes(w AgentWakes) *Service {
	s.agentWakes = w
	return s
}

// RetryWorkerStarts tries the queued worker starts now, in the background.
func (s *Service) RetryWorkerStarts() {
	if s.workers != nil {
		s.retryQueuedSpawns(spawnWake{all: true})
	}
}

// waitingAgents returns the agents whose wakes go before new workers.
func (s *Service) waitingAgents(ctx context.Context) []string {
	if s.agentWakes == nil {
		return nil
	}
	return s.agentWakes.Holding(ctx)
}

// mustWaitForSlot reports whether other starts already wait for a node this
// worker could use, or a sleeping agent waits for room, so that a new start does
// not take a slot out of turn. Starts that wait for an agent provider do not
// count.
func (s *Service) mustWaitForSlot(ctx context.Context, spec domain.WorkerSpec) bool {
	if len(s.waitingAgents(ctx)) > 0 {
		return true
	}
	queue, err := s.store.ListQueuedSpawns(ctx)
	if err != nil {
		log.Warn("list queued worker starts", "err", err)
		return false
	}
	nodes := s.startNodes(ctx, spec)
	return slices.ContainsFunc(queue, func(q *domain.QueuedSpawn) bool {
		return q.WaitingFor == domain.SpawnWaitSlot && (len(nodes) == 0 || len(q.Nodes) == 0 ||
			slices.ContainsFunc(q.Nodes, func(n string) bool { return slices.Contains(nodes, n) }))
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
// It keeps the run ID of a start that has one, and is a new run otherwise.
func (s *Service) putQueuedSpawn(ctx context.Context, spec domain.WorkerSpec, cause error) (*domain.QueuedSpawn, error) {
	now := s.workers.now().UTC()
	q := &domain.QueuedSpawn{
		WorkItemID: spec.WorkItemID, InstanceID: spec.InstanceID, Token: rand.Text(), RunID: cmp.Or(spec.RunID, newWorkerRunID()),
		QueuedAt: now, NextRetryAt: now, KeepWorkspace: spec.KeepWorkspace,
		ExcludedCandidates: quotaExcluded(spec), ReadmittedCandidates: spec.ReadmittedCandidates, SignInShares: spec.SignInShares,
	}
	q.Nodes = s.startNodes(ctx, spec)
	var unusable unusableProviderError
	var budget *budgetWaitError
	var noImage *noImageError
	var held heldError
	var down *runtimeDownError
	if errors.As(cause, &held) {
		q.WaitingFor, q.LastError = domain.SpawnWaitHold, held.Error()
	} else if errors.As(cause, &unusable) {
		q.WaitingFor, q.LastError = unusable.waitsFor(), unusable.Error()
	} else if errors.As(cause, &budget) {
		q.WaitingFor, q.LastError, q.NextRetryAt = domain.SpawnWaitBudget, budget.Error(), budget.retryAt(now)
	} else if errors.As(cause, &noImage) {
		q.WaitingFor, q.LastError, q.NextRetryAt = domain.SpawnWaitImage, noImage.Error(), now.Add(imageRecheckInterval)
	} else if errors.Is(cause, domain.ErrRemoteDeviceBusy) {
		q.WaitingFor = domain.SpawnWaitDevice
		s.noteSpawnAttempt(q, cause)
	} else if errors.As(cause, &down) && !q.KeepWorkspace { // see attemptQueuedSpawn
		q.WaitingFor = domain.SpawnWaitRuntime
		s.noteSpawnAttempt(q, cause)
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
	s.recordSpawnQueued(ctx, inst, q, transitionID, cause)
	if cause != nil {
		s.postWaitingNotice(ctx, q)
	}
}

func (s *Service) recordSpawnQueued(ctx context.Context, inst *domain.WorkflowInstance, q *domain.QueuedSpawn, transitionID string, cause error) {
	payload := map[string]any{"work_item_id": q.WorkItemID, "transition_id": transitionID}
	if cause != nil {
		payload["error"] = q.LastError
		addRolledBackClones(payload, "", cause)
	}
	if q.WaitingFor == domain.SpawnWaitRuntime {
		payload["runtime_down_since"] = s.workers.now().UTC() // see runtimeDownSince
	}
	log.Info("worker start queued", "work_item", q.WorkItemID, "waiting_for", cmp.Or(q.WaitingFor, "slot"), "nodes", q.Nodes)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnQueued, WorkflowID: q.InstanceID, Payload: mustMarshalJSON(payload)})
}

// runtimeDownSince returns when q began to wait for the runtime, which is stored
// in the event that spawnQueued recorded then. QueuedAt can be much older.
func (s *Service) runtimeDownSince(ctx context.Context, q *domain.QueuedSpawn) (time.Time, error) {
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: q.InstanceID, EventType: string(domain.AuditEventWorkerSpawnQueued)})
	if err != nil {
		return time.Time{}, err
	}
	for _, e := range slices.Backward(events) {
		var p struct {
			WorkItemID string    `json:"work_item_id"`
			Since      time.Time `json:"runtime_down_since"`
		}
		if json.Unmarshal(e.Payload, &p) == nil && p.WorkItemID == q.WorkItemID && !p.Since.IsZero() {
			return p.Since, nil
		}
	}
	return q.QueuedAt, nil // the event was not stored
}

// noteRuntimeDown makes q wait for the runtime after an attempt that could not
// reach it. It reports false once q has waited for runtimeDownLimit.
func (s *Service) noteRuntimeDown(ctx context.Context, inst *domain.WorkflowInstance, q *domain.QueuedSpawn, cause error) bool {
	ctx = context.WithoutCancel(ctx)
	now := s.workers.now()
	// After a long time without an attempt, e.g. because Flow was down itself,
	// nobody knows whether the runtime was down all along.
	began := q.WaitingFor != domain.SpawnWaitRuntime || now.Sub(q.NextRetryAt) > runtimeDownLimit
	if !began {
		since, err := s.runtimeDownSince(ctx, q)
		if err != nil {
			log.Warn("queued worker start: audit history", "work_item", q.WorkItemID, "err", err)
		} else if now.Sub(since) >= runtimeDownLimit {
			return false
		}
	}
	if q.WaitingFor != domain.SpawnWaitRuntime {
		q.WaitingFor, q.Attempts, q.Notified = domain.SpawnWaitRuntime, 0, false
	}
	s.noteSpawnAttempt(q, cause)
	if err := s.store.UpdateQueuedSpawn(ctx, q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
	}
	if began {
		s.recordSpawnQueued(ctx, inst, q, "", cause)
	}
	log.Debug("worker start waits for the runtime", "work_item", q.WorkItemID, "attempt", q.Attempts, "next_retry_at", q.NextRetryAt, "err", cause)
	s.notifyWaiting(ctx, q)
	return true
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
	case domain.SpawnWaitSignIn:
		kept := ""
		if q.KeepWorkspace {
			kept = " Its workspace is kept."
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it as soon as someone has signed in.%s\nSign in with the vendor's CLI in the provider's volume, then: in the app, or `flow providers signed-in <name>` · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, kept, item.ID))
		return
	case domain.SpawnWaitProviderKey:
		kept := ""
		if q.KeepWorkspace {
			kept = " Its workspace is kept."
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it as soon as the key is replaced.%s\nReplace the key: in the app, or `flow providers update <name> --secret-file <file>` · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, kept, item.ID))
		return
	case domain.SpawnWaitStart:
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⚠️ Flow worker for %s has not started %s after it was requested, and it is not waiting for a free slot or an agent provider. Flow keeps trying; this notice is not repeated.\nStatus: `flow items worker inspect %s` · Start again: `flow items worker restart %s`",
			itemLabel(item), s.workers.now().Sub(q.QueuedAt).Round(time.Minute), item.ID, item.ID))
		return
	case domain.SpawnWaitBudget:
		kept := ""
		if q.KeepWorkspace {
			kept = " Its workspace is kept."
		}
		s.postWorkerMessage(ctx, inst, channel, item, nil, fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it again at %s, when quota is expected back; no action is needed.%s\nStatus: `flow items worker inspect %s` · Start now: `flow items worker restart %s`",
			itemLabel(item), q.LastError, q.NextRetryAt.UTC().Format(time.RFC3339), kept, item.ID, item.ID))
		return
	case domain.SpawnWaitAccount:
		kept := ""
		if q.KeepWorkspace && s.workers.releaser != nil {
			kept = " Its workspace is kept."
		}
		next := fmt.Sprintf("Then start the worker: `flow items worker restart %s`", item.ID)
		if s.accountLauncher() != nil {
			next = "Flow then starts the worker by itself"
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s.%s This notice is not repeated.\nSign in: in the app, under Hive's accounts · %s · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, kept, next, item.ID))
		return
	case domain.SpawnWaitImage:
		kept := ""
		if q.KeepWorkspace && s.workers.releaser != nil {
			kept = " Its workspace is kept."
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s.%s Add the image to Hive's runtime images, or correct `tool_set` in the instance's runtime config. Flow asks Hive again every %d minutes; this notice is not repeated.\nStatus: `flow items worker inspect %s` · Try now: `flow items worker restart %s`",
			itemLabel(item), q.LastError, kept, int(imageRecheckInterval.Minutes()), item.ID, item.ID))
		return
	case domain.SpawnWaitRuntime:
		// The error names runtime nodes, so it stays out of chat.
		s.postWorkerMessage(ctx, inst, channel, item, nil, fmt.Sprintf(
			"⏳ Flow worker for %s has not started: %s unreachable, retrying. No action is needed; if that lasts for about %d minutes, Flow gives up and says so.\nStatus: `flow items worker inspect %s`",
			itemLabel(item), s.runtimeName(), int(runtimeDownLimit.Minutes()), item.ID))
		return
	case domain.SpawnWaitDevice:
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: its remote device is leased to someone else (%s). Flow tries again on its next worker start passes; this notice is not repeated.\nStatus: `flow items worker inspect %s`",
			itemLabel(item), truncate(q.LastError, 300), item.ID))
		return
	case domain.SpawnWaitProvider:
		add := "Add a provider: `flow providers add`"
		if s.usesHiveAccounts(cfg, item) {
			add = "Add an account in the app, or a provider with `flow providers add`"
		}
		s.postWorkerMessage(ctx, inst, channel, item, notifyMentions(inst, item), fmt.Sprintf(
			"⏳ Flow worker for %s is waiting: %s. Flow starts it as soon as that provider is available.\n%s · Status: `flow items worker inspect %s`",
			itemLabel(item), q.LastError, add, item.ID))
		return
	}
	if q.KeepWorkspace && s.workers.releaser != nil {
		s.postWorkerMessage(ctx, inst, channel, item, nil, fmt.Sprintf(
			"⏳ Flow worker for %s is waiting for a free worker slot on the server that has its workspace, or for that server to answer. Flow starts it there automatically. Do not restart it meanwhile: that discards work it has not pushed.\nStatus: `flow items worker inspect %s`",
			itemLabel(item), item.ID))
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

// dropStart is dropQueuedSpawn that leaves the record of a newer start alone.
func (s *Service) dropStart(ctx context.Context, q *domain.QueuedSpawn) {
	if err := s.store.DeleteQueuedSpawnToken(context.WithoutCancel(ctx), q.WorkItemID, q.Token); err != nil {
		log.Warn("queued worker start not removed", "work_item", q.WorkItemID, "err", err)
	}
}

// dropWaitingSpawn is dropQueuedSpawn for a start that waits for a slot or a
// provider; a start in progress is kept.
func (s *Service) dropWaitingSpawn(ctx context.Context, itemID string) {
	ctx = context.WithoutCancel(ctx)
	q, err := s.store.GetQueuedSpawn(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) {
		return
	}
	if err != nil {
		log.Warn("queued worker start not read", "work_item", itemID, "err", err)
		return
	}
	if q.WaitingFor == domain.SpawnWaitStart {
		return
	}
	if err := s.store.DeleteQueuedSpawnToken(ctx, itemID, q.Token); err != nil {
		log.Warn("queued worker start not removed", "work_item", itemID, "err", err)
	}
}

// noticeSlowStart posts one notice for a start that waits for nothing and has
// still not ended startNoticeAfter after it was requested.
func (s *Service) noticeSlowStart(ctx context.Context, q *domain.QueuedSpawn) {
	w := s.workers
	if q.Notified || w.startNoticeAfter <= 0 || w.now().Sub(q.QueuedAt) < w.startNoticeAfter {
		return
	}
	log.Warn("worker has not started yet", "work_item", q.WorkItemID, "requested_at", q.QueuedAt)
	s.notifyWaiting(ctx, q)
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
//
// Starts of an instance that uses its whole slot_share are passed over, and go
// last: they get the slots that no start of another instance is waiting for.
//
// Wakes of agents that wait for room go before all of them. Only a start that
// an earlier Flow process left is still run, since its worker may be running.
func (s *Service) spawnQueuePass(ctx context.Context, wake spawnWake) {
	if s.agentWakes != nil {
		s.agentWakes.RetryForRoom(ctx)
	}
	view, err := s.orderedSpawnQueue(ctx)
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
	// try starts q unless its nodes are full or it is not due yet.
	try := func(q *domain.QueuedSpawn) {
		// Asked every time: a wake may have been refused during this pass.
		if len(s.waitingAgents(ctx)) > 0 {
			s.notifyWaiting(ctx, q)
			return
		}
		others := view.otherNodes(q)
		free := func(n string) bool { return !blocked[n] }
		if len(q.Nodes) > 0 && !slices.ContainsFunc(q.Nodes, free) && !slices.ContainsFunc(others, free) {
			s.notifyWaiting(ctx, q)
			return
		}
		if !wake.covers(q, others) && q.NextRetryAt.After(s.workers.now()) {
			block(q)
			return
		}
		// On the item's op queue, so it cannot overlap a stop or restart.
		done := make(chan spawnOutcome, 1)
		avoid := slices.Collect(maps.Keys(blocked)) // earlier starts wait for these
		s.runWorkerOp(q.WorkItemID, func(ctx context.Context) { done <- s.attemptQueuedSpawn(ctx, q, avoid...) })
		switch <-done {
		case spawnStarted: // there may be more free slots
			wake.nodes = append(wake.nodes, q.Nodes...)
			if n, ok := view.used[q.InstanceID]; ok {
				view.used[q.InstanceID] = n + 1
			}
		case spawnWaiting:
			block(q)
		}
	}
	var passedOver []*domain.QueuedSpawn
	for _, q := range view.queue {
		leftover := q.WaitingFor == domain.SpawnWaitStart
		if leftover {
			s.noticeSlowStart(ctx, q)
			if s.workers.ownsStart(q) {
				continue // running now
			}
		}
		if s.heldQueued(ctx, q) {
			continue // nothing starts while held; it holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitBudget && q.NextRetryAt.After(s.workers.now()) {
			continue // no quota before then; it holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitDevice && q.NextRetryAt.After(s.workers.now()) {
			continue // its device is busy; it holds nobody back either
		}
		if q.WaitingFor == domain.SpawnWaitRuntime && !wake.covers(q, view.otherNodes(q)) && q.NextRetryAt.After(s.workers.now()) {
			continue // the runtime was down; it holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitImage && q.NextRetryAt.After(s.workers.now()) {
			continue // Hive has no image for it; it holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitAccount {
			if wake.all && s.accountLauncher() != nil {
				q.NextRetryAt = time.Time{} // checking is cheap
			}
			if q.NextRetryAt.After(s.workers.now()) {
				continue // looks for a sign-in or another account only now and then
			}
		}
		if s.waitsForProvider(ctx, q, blocked) {
			continue
		}
		// A leftover start may have a running worker to adopt, so it waits for
		// nobody, and nobody waits for it.
		if leftover = leftover && q.WaitingFor == domain.SpawnWaitStart; leftover {
			if q.NextRetryAt.After(s.workers.now()) || s.workers.busy(q.WorkItemID) {
				continue
			}
			s.runWorkerOp(q.WorkItemID, func(ctx context.Context) { _ = s.attemptQueuedSpawn(ctx, q) })
			continue
		}
		if s.atSlotShare(ctx, view, q.InstanceID) {
			passedOver = append(passedOver, q)
			continue
		}
		try(q)
	}
	for _, q := range passedOver {
		if s.workers.deferToNextPass(wake) {
			return // a start of another instance may have joined the queue
		}
		try(q)
	}
}

// deferToNextPass reports whether another pass is due, and hands wake to it.
func (w *workerState) deferToNextPass(wake spawnWake) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wakePending {
		w.wake.all = w.wake.all || wake.all
		w.wake.nodes = append(w.wake.nodes, wake.nodes...)
	}
	return w.wakePending
}

// waitsForProvider reports whether a queued start has no usable agent provider,
// and updates q when that has changed. blocked are the nodes that earlier starts
// wait for: one whose provider has arrived must not overtake those.
func (s *Service) waitsForProvider(ctx context.Context, q *domain.QueuedSpawn, blocked map[string]bool) bool {
	if !s.workersNeedProvider() && !q.WaitingFor.ForProvider() {
		return false
	}
	if item, inst, _, cfg, _, err := s.itemWorkerContext(ctx, q.WorkItemID); err == nil && s.usesHiveAccounts(cfg, item) {
		return s.waitsForAccount(ctx, q, cfg, inst, item, blocked)
	}
	_, err := s.currentSpec(ctx, domain.WorkerSpec{WorkItemID: q.WorkItemID})
	var unusable unusableProviderError
	if errors.As(err, &unusable) {
		s.noteUnusableProvider(ctx, q, unusable)
		return true
	}
	if q.WaitingFor.ForProvider() || q.WaitingFor == domain.SpawnWaitAccount {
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
		if w := unusable.waitsFor(); q.WaitingFor != w && (w == domain.SpawnWaitProviderKey || w == domain.SpawnWaitSignIn) {
			q.Notified = false // an earlier notice did not ask for a new key or sign-in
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

// attemptQueuedSpawn makes one attempt to start a queued worker, with the
// instance's current config, unless the start is no longer wanted.
//
// It also runs again a start that an earlier Flow process left (SpawnWaitStart):
// a worker that is running already is adopted, since it may have done work, and
// any other leftover of it is replaced. A leftover start that is no longer
// wanted has its worker removed, because it may have been created.
//
// It does not use the nodes avoid if the worker can start elsewhere.
func (s *Service) attemptQueuedSpawn(ctx context.Context, q *domain.QueuedSpawn, avoid ...string) spawnOutcome {
	cur, err := s.store.GetQueuedSpawn(ctx, q.WorkItemID)
	if err != nil || cur.Token != q.Token {
		return spawnDropped
	}
	*q = *cur // may have changed since the pass listed it
	if s.heldQueued(ctx, q) {
		return spawnDropped // still stored; tried again once the hold is released
	}
	leftover := q.WaitingFor == domain.SpawnWaitStart
	item, inst, tmpl, cfg, ok, err := s.itemWorkerContext(ctx, q.WorkItemID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		log.Warn("queued worker start: item lookup", "work_item", q.WorkItemID, "err", err)
		return spawnDropped // still stored; tried again on the next pass
	}
	if err == nil && ok {
		_, ok = workerStepKeys(tmpl, cfg)[item.CurrentStepID]
		peer, perr := s.peerBinding(ctx, item.ID)
		if perr != nil {
			log.Warn("queued worker start: peer revision lookup", "work_item", q.WorkItemID, "err", perr)
			return spawnDropped // still stored; tried again on the next pass
		}
		ok = ok && peer == nil
	}
	if err != nil || !ok {
		log.Info("queued worker start dropped; the item no longer needs a worker", "work_item", q.WorkItemID)
		s.dropStart(ctx, q)
		s.endPendingRun(ctx, q.WorkItemID, q.RunID, domain.WorkerRunEnd{Outcome: domain.WorkerRunWithdrawn})
		if leftover || q.KeepWorkspace {
			s.removeAbandonedStart(ctx, inst, q)
		}
		return spawnDropped
	}
	if leftover && s.startOutcomeStored(ctx, q) {
		s.dropStart(ctx, q)
		return spawnDropped
	}
	// A kept workspace holds the work of a worker that had already started, so
	// that one goes on.
	if !q.KeepWorkspace {
		if person, ok := s.waitsForPerson(ctx, item); ok {
			s.dropStart(ctx, q)
			s.endPendingRun(ctx, q.WorkItemID, q.RunID, domain.WorkerRunEnd{Outcome: domain.WorkerRunWithdrawn, Reason: "a person is assigned"})
			if leftover {
				s.removeAbandonedStart(ctx, inst, q)
			}
			s.skipForPerson(ctx, inst, item, person)
			return spawnDropped
		}
	}
	if err := s.requireApprovals(ctx, item.ID); err != nil {
		log.Info("queued worker start waits", "work_item", item.ID, "err", err)
		return spawnDropped // still stored; tried again on the next pass
	}

	if q.RunID == "" { // stored by an older version
		q.RunID = newWorkerRunID()
		if err := s.store.UpdateQueuedSpawn(context.WithoutCancel(ctx), q); err != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
			return spawnDropped // still stored; tried again on the next pass
		}
	}
	base := s.workerSpec(cfg, inst, item, nil)
	base.RunID = q.RunID
	if q.KeepWorkspace {
		base.KeepWorkspace = true
		if base.WorkspaceNode, err = s.lastWorkerNode(ctx, q.WorkItemID, q.InstanceID); err != nil {
			log.Warn("queued worker start: audit history", "work_item", q.WorkItemID, "err", err)
			return spawnDropped // still stored; tried again on the next pass
		}
	}
	if q.WaitingFor == domain.SpawnWaitImage {
		s.readmitCandidates(ctx, q, cfg, inst, item)
	}
	base.ExcludedCandidates, base.ReadmittedCandidates, base.SignInShares = q.ExcludedCandidates, q.ReadmittedCandidates, q.SignInShares
	if q.WaitingFor == domain.SpawnWaitBudget {
		// The quota wait is over: accounts that ran out may have been reset.
		base.ExcludedCandidates, base.ReadmittedCandidates = nil, 0
	}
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
	var routeErr error
	if err == nil {
		spec, routeErr = s.routeSpec(ctx, spec)
		var budget *budgetWaitError
		if errors.As(routeErr, &budget) {
			s.noteBudgetWait(ctx, q, budget, base)
			return spawnDropped // holds nobody back
		}
		var noImage *noImageError
		if errors.As(routeErr, &noImage) {
			s.noteImageWait(ctx, q, noImage.Error(), base)
			return spawnDropped // holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitImage && errors.Is(routeErr, domain.ErrRuntimeUnavailable) {
			// Hive cannot be asked now; it still waits for the image.
			s.noteImageWait(ctx, q, q.LastError, base)
			return spawnDropped
		}
		var signIn accountSignInError
		if errors.As(routeErr, &signIn) {
			s.noteAccountWait(ctx, q, signIn.waitsFor(), signIn.Error())
			return spawnDropped // holds nobody back
		}
		if q.WaitingFor == domain.SpawnWaitAccount && errors.Is(routeErr, domain.ErrRuntimeUnavailable) {
			// Hive cannot be asked now; it still waits for the sign-in.
			s.noteAccountWait(ctx, q, q.WaitingFor, q.LastError)
			return spawnDropped
		}
		err = routeErr
	}
	if err == nil {
		spec, err = s.withRemoteDevices(ctx, spec)
	}
	var h domain.WorkerHandle
	var removeErr error
	staleDown := false // the runtime could not be reached about a previous worker
	rec, terr := s.store.GetWorkerTeardown(ctx, q.WorkItemID)
	// Checked after reading the teardown: a stop stores its teardown and drops
	// the start at once, so the teardown is older than a start still stored.
	if current, cerr := s.startIsCurrent(ctx, q); cerr != nil || !current {
		return s.supersededStart(q, cerr)
	}
	if err == nil && terr != nil && !errors.Is(terr, domain.ErrNotFound) {
		// Starting now could reuse a worker that is about to be removed.
		log.Warn("queued worker start: teardown lookup", "work_item", q.WorkItemID, "err", terr)
		return spawnDropped // still stored; tried again on the next pass
	} else if err == nil && terr == nil && !rec.KeepWorkspace && !leftover {
		if rec.Attempts == 0 {
			return spawnDropped // newer than q, and about to drop it
		}
		// q was requested after it (see attemptTeardown), and waits for it.
		if terr := s.attemptTeardownForStart(ctx, inst, rec); terr != nil {
			err = staleWorkerError(terr)
			staleDown = errors.Is(terr, domain.ErrRuntimeUnavailable)
		}
	} else if err == nil && terr == nil {
		// Otherwise its retry would remove the new worker. A leftover start
		// is newer than any teardown (see attemptTeardown), as in queueSpawn.
		removeErr = s.attemptTeardown(ctx, inst, rec, "")
		if rec.KeepWorkspace && errors.Is(removeErr, domain.ErrValidation) {
			// The worker's node was taken out of Flow's configuration. Nothing
			// can be removed there, and the launcher reports the lost workspace.
			removeErr = s.store.DeleteWorkerTeardown(context.WithoutCancel(ctx), rec.WorkItemID, rec.Token)
		}
		err = removeErr
	}
	adopted, runningVM := false, ""
	running := false
	if err == nil && (leftover || q.WaitingFor == domain.SpawnWaitRuntime) && s.workers.inspector != nil {
		var vm string
		spec, vm, running, err = s.findStarted(ctx, q, spec)
		if staleDown = err != nil; leftover && running {
			adopted, runningVM = true, vm
		}
	}
	var skipped []string
	if !running {
		spec, skipped = s.withoutNodes(spec, avoid)
	}
	launched := err == nil
	if launched {
		// The steps above can take long. A stop from here on removes the worker
		// after this attempt, as its teardown waits on the item's op queue.
		if current, cerr := s.startIsCurrent(ctx, q); cerr != nil || !current {
			return s.supersededStart(q, cerr)
		}
		// Returns a running worker as it is, and replaces anything else.
		h, spec, err = s.launchWorker(ctx, spec, runningVM)
		err = waitForSkipped(err, skipped)
	}
	if err != nil {
		// A start that was stopped meanwhile neither waits nor has failed.
		if current, cerr := s.startIsCurrent(context.WithoutCancel(ctx), q); cerr == nil && !current {
			return s.supersededStart(q, nil)
		}
	}
	var budget *budgetWaitError
	switch {
	case errors.As(err, &unusable):
		s.noteAccountWait(ctx, q, unusable.waitsFor(), unusable.Error())
		return spawnDropped // holds nobody back
	case errors.As(err, &budget):
		s.noteBudgetWait(ctx, q, budget, base)
		return spawnDropped
	}
	if errors.Is(err, domain.ErrWorkspaceLost) {
		q.KeepWorkspace, q.Nodes = false, s.candidateNodes(cfg.NodeURL, cfg.NodeURLs)
		if uerr := s.store.UpdateQueuedSpawn(context.WithoutCancel(ctx), q); uerr != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", uerr)
			return spawnDropped // still stored; tried again on the next pass
		}
		s.noteLostWorkspace(ctx, inst, cfg, item, err)
		return s.attemptQueuedSpawn(ctx, q, avoid...)
	}
	if errors.Is(err, domain.ErrCredentialShareRefused) {
		// Try the next candidate. Each round rules out one more account.
		q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
		q.SignInShares = q.SignInShares.With(spec.CredentialShare, time.Time{})
		if uerr := s.store.UpdateQueuedSpawn(context.WithoutCancel(ctx), q); uerr != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", uerr)
			return spawnDropped // still stored; tried again on the next pass
		}
		s.noteRefusedAccount(ctx, inst, spec, "", err)
		return s.attemptQueuedSpawn(ctx, q, avoid...)
	}
	if (leftover || q.WaitingFor == domain.SpawnWaitRuntime) && errors.Is(err, domain.ErrWorkerCapacity) {
		// From now on it waits for a slot like any other start.
		q.WaitingFor, q.Notified = domain.SpawnWaitSlot, false
		s.recordAudit(context.WithoutCancel(ctx), inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnQueued, WorkflowID: q.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": q.WorkItemID, "transition_id": "", "error": err.Error()})})
	}
	// The runtime cannot be reached. The starts that wait longer than
	// runtimeDownLimit for it are left to the cases below: those with a kept
	// workspace, leftover ones, and those that already wait for a slot.
	runtimeDown := (launched || staleDown) && errors.Is(err, domain.ErrRuntimeUnavailable) && !errors.Is(err, domain.ErrWorkerCapacity) &&
		!q.KeepWorkspace && !leftover && (q.WaitingFor != domain.SpawnWaitSlot || q.Attempts == 0)
	switch {
	case runtimeDown:
		q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
		if !s.noteRuntimeDown(ctx, inst, q, err) {
			s.dropStart(ctx, q)
			s.spawnFailed(context.WithoutCancel(ctx), inst, spec, "", fmt.Errorf("%s unreachable for %d minutes: %w", s.runtimeName(), int(runtimeDownLimit.Minutes()), err))
		}
		return spawnDropped // holds nobody back
	case errors.Is(err, domain.ErrRemoteDeviceBusy):
		// Temporary: wait and try again, with one notice for the item.
		if q.WaitingFor != domain.SpawnWaitDevice {
			q.WaitingFor, q.Notified = domain.SpawnWaitDevice, false
		}
		q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
		s.noteSpawnAttempt(q, err)
		log.Info("worker start waits for its remote device", "work_item", q.WorkItemID, "next_retry_at", q.NextRetryAt, "err", err)
		storeCtx := context.WithoutCancel(ctx)
		if uerr := s.store.UpdateQueuedSpawn(storeCtx, q); uerr != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", uerr)
		}
		s.notifyWaiting(storeCtx, q)
		return spawnDropped // holds nobody back
	case err == nil:
		s.dropStart(ctx, q)
		if leftover {
			log.Info("worker start resumed after a restart", "work_item", q.WorkItemID, "adopted", adopted)
		}
		s.workerSpawned(ctx, inst, spec, "", h, adopted)
		return spawnStarted
	case errors.Is(err, domain.ErrWorkerCapacity), removeErr != nil,
		// A short outage must not cost the item its saved work.
		q.KeepWorkspace && errors.Is(err, domain.ErrRuntimeUnavailable),
		// A node that was full and is now unreachable (e.g. restarting with
		// a higher limit) must not cost the item its place.
		q.Attempts > 0 && errors.Is(err, domain.ErrRuntimeUnavailable),
		// A leftover start may have a worker running there.
		leftover && errors.Is(err, domain.ErrRuntimeUnavailable),
		// Hive could not be asked for the routing candidates.
		routeErr != nil && errors.Is(err, domain.ErrRuntimeUnavailable):
		if q.WaitingFor == domain.SpawnWaitBudget || q.WaitingFor == domain.SpawnWaitImage || q.WaitingFor == domain.SpawnWaitDevice || q.WaitingFor == domain.SpawnWaitAccount || q.WaitingFor == domain.SpawnWaitRuntime || q.WaitingFor.ForProvider() {
			// From now on it waits for a slot or for Hive, not for quota, an
			// image, a device, a sign-in, a provider or the runtime.
			q.WaitingFor, q.Notified = domain.SpawnWaitSlot, false
		}
		q.ExcludedCandidates, q.ReadmittedCandidates = base.ExcludedCandidates, base.ReadmittedCandidates
		s.noteSpawnAttempt(q, err)
		log.Debug("queued worker still waiting", "work_item", q.WorkItemID, "attempt", q.Attempts, "next_retry_at", q.NextRetryAt, "err", err)
		storeCtx := context.WithoutCancel(ctx)
		if uerr := s.store.UpdateQueuedSpawn(storeCtx, q); uerr != nil {
			log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", uerr)
		}
		if q.WaitingFor == domain.SpawnWaitStart {
			return spawnWaiting // noticeSlowStart posts its notice when it is due
		}
		s.notifyWaiting(storeCtx, q)
		return spawnWaiting
	default:
		s.dropStart(ctx, q)
		s.spawnFailed(ctx, inst, spec, "", err)
		return spawnDropped
	}
}

// startIsCurrent reports whether q is still stored, and not dropped or replaced
// by a stop, a restart or a move of its item.
func (s *Service) startIsCurrent(ctx context.Context, q *domain.QueuedSpawn) (bool, error) {
	cur, err := s.store.GetQueuedSpawn(ctx, q.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return cur.Token == q.Token, nil
}

// supersededStart ends an attempt whose start is no longer stored, or, with err,
// could not be looked up and is tried again on the next pass. What the start
// left is removed by the teardown that superseded it.
func (s *Service) supersededStart(q *domain.QueuedSpawn, err error) spawnOutcome {
	if err != nil {
		log.Warn("queued worker start: record lookup", "work_item", q.WorkItemID, "err", err)
	} else {
		log.Info("queued worker start dropped; it was stopped or replaced meanwhile", "work_item", q.WorkItemID)
	}
	return spawnDropped
}

// noteLostWorkspace records and announces that a worker starts in a fresh
// workspace although its old one was to be kept.
func (s *Service) noteLostWorkspace(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, err error) {
	ctx = context.WithoutCancel(ctx)
	log.Warn("the worker's kept workspace is gone; starting afresh", "work_item", item.ID, "err", err)
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventWorkerSpawnQueued, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "transition_id": "", "workspace_lost": true, "error": err.Error()})})
	// The error names runtime nodes, so it stays out of chat.
	s.postWorkerMessage(ctx, inst, s.workerNotifyChannel(ctx, inst, cfg, item), item, notifyMentions(inst, item), fmt.Sprintf(
		"⚠️ Flow worker for %s starts again in a fresh workspace, because its old one is gone. Work that the earlier worker had not pushed is lost.\nStatus: `flow items worker inspect %s`",
		itemLabel(item), item.ID))
}

// startOutcomeStored reports whether the outcome of a leftover start was stored
// before Flow stopped, so that only its record is left to remove.
func (s *Service) startOutcomeStored(ctx context.Context, q *domain.QueuedSpawn) bool {
	hist, err := s.workerHistories(ctx, q.InstanceID)
	if err != nil {
		log.Warn("leftover worker start: audit history", "work_item", q.WorkItemID, "err", err)
		return false // starting again adopts a running worker
	}
	h := hist[q.WorkItemID]
	if h == nil {
		return false
	}
	requested := q.QueuedAt.Truncate(time.Millisecond)
	for _, e := range []*domain.AuditEvent{h.spawned, h.spawnFailed} {
		if e != nil && !e.OccurredAt.Truncate(time.Millisecond).Before(requested) {
			return true
		}
	}
	return false
}

// removeAbandonedStart removes what a start left for an item that no longer needs
// a worker: the worker that a leftover start may have created, or the workspace
// that was kept for the start. An outstanding teardown that removes everything is
// left to the reconciler.
func (s *Service) removeAbandonedStart(ctx context.Context, inst *domain.WorkflowInstance, q *domain.QueuedSpawn) {
	ctx = context.WithoutCancel(ctx)
	if rec, err := s.store.GetWorkerTeardown(ctx, q.WorkItemID); err == nil && !rec.KeepWorkspace {
		return
	}
	rec := &domain.WorkerTeardown{
		WorkItemID: q.WorkItemID, InstanceID: q.InstanceID, Token: rand.Text(),
		NextRetryAt: s.workers.now().UTC().Add(teardownRetryDelays[0]),
	}
	if len(q.Nodes) == 1 { // otherwise it can be on any node, unless its run knows (teardownNode)
		rec.NodeURL = q.Nodes[0]
	}
	if err := s.store.PutWorkerTeardown(ctx, rec); err != nil {
		log.Error("worker teardown not persisted; it will not be retried after a restart", "work_item", q.WorkItemID, "err", err)
	}
	_ = s.attemptTeardown(ctx, inst, rec, "")
}
