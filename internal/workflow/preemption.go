// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Preemption: the host of a worker is reclaimed or drained, so the worker ends
// although nothing is wrong with it. Flow starts it again by itself, on any node
// and in a fresh workspace, because the old one went with the host. What the worker
// pushed before it ended is handed to the next one. None of this needs chat or a
// model.

// maxPreemptionResumes is how often in a row Flow starts an item's worker again
// after a preemption. The next one is reported like a crash. The count starts anew
// when someone restarts the worker or the item leaves its worker steps.
const maxPreemptionResumes = 5

// preemption is the part of deathPayload about a worker whose host was taken away.
type preemption struct {
	Preempted bool `json:"preempted,omitempty"`
	// Preemptions counts the preemptions in a row, with this one.
	Preemptions int `json:"preemptions,omitempty"`
	// Checkpoint says what became of this worker's unpushed work.
	Checkpoint *domain.Checkpoint `json:"checkpoint,omitempty"`
	// Recovery is the latest commit that is known to be saved, by this worker or an
	// earlier one.
	Recovery *domain.RecoveryPoint `json:"recovery,omitempty"`
}

// eventMisdirected says why an event is not about the item's current worker, as far
// as the event names more than a VM (see eventIsStale for that), or returns "".
func (s *Service) eventMisdirected(ctx context.Context, ev *domain.WorkerEvent, itemID string, spawned *domain.AuditEvent) string {
	switch {
	case ev.WorkItemID != "" && ev.WorkItemID != itemID, ev.Checkpoint != nil && ev.Checkpoint.WorkItemID != "" && ev.Checkpoint.WorkItemID != itemID:
		return "it names another work item"
	case ev.RunID != "" && ev.RunID != spawnedRouting(spawned).WorkerRunID:
		return "it names another worker run"
	}
	if ev.SpawnAttemptID != "" {
		cur, err := s.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_"+itemID)
		if err != nil || cur == nil || cur.SpawnAttemptID != ev.SpawnAttemptID {
			return "it names another spawn attempt"
		}
	}
	// The VMs of an item share their name, so a name alone can mean an earlier one.
	if ev.Preempted() && ev.VMID == "" && ev.RunID == "" && ev.SpawnAttemptID == "" {
		return "a preemption has to name the VM, run or spawn attempt"
	}
	return ""
}

// otherCause reports whether the runtime gave a definite reason of its own for an
// exit, so that an announced preemption was not what ended the worker.
func otherCause(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "oom", "oom_killed", "out of memory", "max_duration", "time_limit", "idle_timeout", "stopped_ttl", "health":
		return true
	}
	return false
}

// notePreemption adds to p, the death of a worker, that its host was taken away and
// what the worker's receipt is worth. It reports false, and changes nothing, if the
// worker ended for another reason.
func (s *Service) notePreemption(p *deathPayload) bool {
	announced, receipt := s.workers.knownPreemption(p.WorkItemID, p.SpawnEventID)
	if !domain.WorkerPreempted(p.ExitReason) && (!announced || otherCause(p.ExitReason)) {
		return false
	}
	p.Preempted, p.Checkpoint = true, domain.VerifyCheckpoint(receipt, p.WorkItemID)
	return true
}

// pastPreemptions is what is recorded about an item's preemptions since it last
// entered its worker steps.
type pastPreemptions struct {
	inARow   int
	recovery *domain.RecoveryPoint
}

// preemptions reads the item's pastPreemptions. steps are its worker steps.
func (s *Service) preemptions(ctx context.Context, item *domain.WorkItem, steps map[string]string) (pastPreemptions, error) {
	var past pastPreemptions
	moves, err := s.store.GetTransitionHistory(ctx, item.ID)
	if err != nil {
		return past, err
	}
	var left time.Time // handed in or withdrawn: what was saved before is history
	for _, m := range moves {
		if _, in := steps[m.ToStepID]; !in && m.Timestamp.After(left) {
			left = m.Timestamp
		}
	}
	events, err := s.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: item.InstanceID, Since: left})
	if err != nil {
		return past, err
	}
	for _, e := range events {
		switch e.Type {
		case domain.AuditEventWorkerPreempted, domain.AuditEventWorkerExited, domain.AuditEventWorkerReaped,
			domain.AuditEventWorkerRestarted, domain.AuditEventWorkerStopped:
		default:
			continue
		}
		var p deathPayload
		if json.Unmarshal(e.Payload, &p) != nil || p.WorkItemID != item.ID {
			continue
		}
		switch {
		case p.Preempted:
			past.inARow++
			if p.Recovery != nil {
				past.recovery = p.Recovery
			}
		case e.Type == domain.AuditEventWorkerRestarted && !restartedByFlow(e.AgentID), e.Type == domain.AuditEventWorkerStopped:
			past.inARow = 0
		}
	}
	return past, nil
}

// withRecovery adds the commit from which the worker of spec should go on, if an
// earlier one saved its work when its host was taken away.
func (s *Service) withRecovery(ctx context.Context, spec domain.WorkerSpec) domain.WorkerSpec {
	item, _, tmpl, cfg, _, err := s.itemWorkerContext(ctx, spec.WorkItemID)
	var past pastPreemptions
	if err == nil {
		past, err = s.preemptions(ctx, item, workerStepKeys(tmpl, cfg))
	}
	if err != nil {
		log.Warn("worker starts without the recovery point of an earlier one, if there is any", "work_item", spec.WorkItemID, "err", err)
	}
	spec.Recovery = past.recovery
	return spec
}

// resumePreempted records the death p of a worker whose host was taken away and
// starts the worker again. It reports false, with nothing recorded, if that has
// happened too often in a row. It runs on the item's op queue, after the caller
// checked that the worker is the current one and that nobody stopped it.
//
// The start is stored first. From then on a restart of Flow goes on with it, and
// the record of the death keeps it from being stored twice. A stop or a move of the
// item drops it at any time.
func (s *Service) resumePreempted(ctx context.Context, inst *domain.WorkflowInstance, cfg runtimeInstanceConfig, item *domain.WorkItem, node string, p *deathPayload, route spawnedRoute) bool {
	retry := func(what string, err error) bool {
		log.Warn("preempted worker not resumed yet; will retry", "work_item", item.ID, "problem", what, "err", err)
		return true // nothing is recorded yet, so the sweep comes back
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return retry("template", err)
	}
	past, err := s.preemptions(ctx, item, workerStepKeys(tmpl, cfg))
	if err != nil {
		return retry("history", err)
	}
	p.Preemptions, p.Recovery = past.inARow+1, past.recovery
	if saved := p.Checkpoint.RecoveryPoint(); saved != nil {
		p.Recovery = saved
	}
	if past.inARow >= maxPreemptionResumes {
		return false
	}

	spec := s.workerSpec(cfg, inst, item, nil)
	spec.RunID = newWorkerRunID()
	spec.ExcludedCandidates, spec.ReadmittedCandidates, spec.SignInShares = route.Excluded, route.Readmitted, route.SignInShares
	token := s.putStart(spec)
	q, err := s.store.GetQueuedSpawn(ctx, item.ID)
	if err != nil || q.Token != token {
		s.forgetStart(ctx, item.ID, token)
		return retry("start not stored", err)
	}
	// A stop or move that came before the start was stored did not drop it.
	hist, err := s.workerHistories(ctx, inst.ID)
	if h := hist[item.ID]; err != nil || !h.awaitingLiveness() || h.spawned.ID != p.SpawnEventID {
		s.forgetStart(ctx, item.ID, token)
		return retry("the worker was stopped or replaced meanwhile", err)
	}
	if _, err := s.store.GetWorkerTeardown(ctx, item.ID); err == nil {
		s.forgetStart(ctx, item.ID, token)
		return retry("the worker is being removed", nil)
	}

	s.recordWorkerDeath(ctx, inst, domain.AuditEventWorkerPreempted, *p)
	log.Warn("worker's host was taken away; starting the worker again", "work_item", item.ID, "reason", p.ExitReason,
		"checkpoint", p.Checkpoint.Status, "preemptions", p.Preemptions)
	_ = s.attemptTeardown(ctx, inst, s.putTeardown(ctx, item, node, false), "")

	// The old worker is gone, or its removal is tried again before the next start.
	// The start now waits for a slot like any other.
	q.WaitingFor = domain.SpawnWaitSlot
	if err := s.store.UpdateQueuedSpawn(context.WithoutCancel(ctx), q); err != nil {
		log.Warn("queued worker start not updated; it is run as one that was left behind", "work_item", item.ID, "err", err)
	}
	s.workers.disownStart(item.ID, token)
	if current, err := s.startIsCurrent(ctx, q); err == nil && current {
		s.spawnQueued(ctx, inst, q, "", nil)
	}
	s.retryQueuedSpawns(spawnWake{})
	return true
}

// disownStart leaves a stored start to the queue.
func (w *workerState) disownStart(itemID, token string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.starting[itemID] == token {
		delete(w.starting, itemID)
	}
}
