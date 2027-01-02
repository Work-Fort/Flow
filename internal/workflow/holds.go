// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// maxHoldReason limits a hold's reason.
const maxHoldReason = 2000

// CreateHoldInput is an authorized request to hold a target. Actor is the
// person; Delegate the service acting for them, if any.
type CreateHoldInput struct {
	TargetKind, TargetID string
	Reason               string
	Actor, Delegate      domain.HoldActor
}

// CreateHold records a hold in state accepted, or returns the target's open
// hold and false. A new hold carries the target's current attempt and is
// delivered to the runner (which pulls it) and to Nexus in parallel.
func (s *Service) CreateHold(ctx context.Context, in CreateHoldInput) (*domain.Hold, bool, error) {
	if err := domain.ValidateHoldTarget(in.TargetKind, in.TargetID); err != nil {
		return nil, false, err
	}
	reason := strings.TrimSpace(in.Reason)
	if len(reason) > maxHoldReason {
		return nil, false, fmt.Errorf("%w: reason is longer than %d bytes", domain.ErrValidation, maxHoldReason)
	}
	now := time.Now()
	h := &domain.Hold{
		ID: newID("hld"), TargetKind: in.TargetKind, TargetID: in.TargetID, State: domain.HoldAccepted,
		Actor: in.Actor, Delegate: in.Delegate, Reason: reason, Origin: domain.HoldOriginFlow,
		CreatedAt: now, UpdatedAt: now,
	}
	if a, err := s.CurrentHoldAttempt(ctx, in.TargetKind, in.TargetID); err == nil {
		h.AttemptID = a.Key()
	}
	stored, created, err := s.store.CreateHold(ctx, h)
	if err != nil {
		return nil, false, err
	}
	if created {
		s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldCreated, stored, in.Actor, in.Delegate, ""), stored)
		s.toolVMHeld(ctx, stored)
		// The worker's VM may have been recorded since the attempt was read.
		// The hold is stored, so this runs even if the caller is gone.
		ctx := context.WithoutCancel(ctx)
		if a, err := s.CurrentHoldAttempt(ctx, in.TargetKind, in.TargetID); err != nil {
			log.Warn("hold: current attempt not read", "hold", stored.ID, "err", err)
		} else {
			before := stored.AttemptID
			var moved bool
			stored, moved = s.moveHoldToAttempt(ctx, stored, a)
			if !moved && stored.AttemptID != before {
				return stored, created, nil // whoever moved it delivers it
			}
		}
		go s.deliverHold(stored)
	}
	return stored, created, nil
}

// GetHold returns a hold by ID.
func (s *Service) GetHold(ctx context.Context, id string) (*domain.Hold, error) {
	return s.store.GetHold(ctx, id)
}

// ActiveHold returns a target's open hold, or nil when it has none.
func (s *Service) ActiveHold(ctx context.Context, kind, id string) (*domain.Hold, error) {
	if err := domain.ValidateHoldTarget(kind, id); err != nil {
		return nil, err
	}
	h, err := s.store.ActiveHold(ctx, kind, id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return h, nil
}

// ReleaseHold releases a hold of the given generation. A stale generation or
// a released hold is a *domain.HoldConflictError. The Nexus VM hold is
// released too, without a thaw. A hold of origin "nexus" stays open until
// Nexus reports it released.
func (s *Service) ReleaseHold(ctx context.Context, id string, generation uint32, by, delegate domain.HoldActor) (*domain.Hold, error) {
	before, err := s.store.GetHold(ctx, id)
	if err != nil {
		return nil, err
	}
	if before.Origin == domain.HoldOriginNexus {
		if before.Generation != generation {
			return nil, &domain.HoldConflictError{Code: domain.HoldConflictStaleGeneration, Hold: before}
		}
		if !before.Open() {
			return nil, &domain.HoldConflictError{Code: domain.HoldConflictAlreadyReleased, Hold: before}
		}
		if err := s.releaseNexusVM(ctx, before); err != nil {
			return nil, fmt.Errorf("release the Nexus VM hold: %w", err)
		}
		s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldUpdated, before, by, delegate, before.State), before)
		return before, nil
	}
	h, err := s.store.ReleaseHold(ctx, id, generation, by, delegate, time.Now())
	if err != nil {
		return nil, err
	}
	s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldReleased, h, by, delegate, before.State), h)
	s.awaitVMStop(ctx, h, before.State)
	s.holdReleased(h)
	s.notifyHold(h)
	go func() {
		if err := s.releaseNexusVM(context.Background(), h); err != nil {
			log.Warn("hold: release nexus VM hold", "hold", h.ID, "err", err)
		}
	}()
	return h, nil
}

func holdAudit(ty domain.AuditEventType, h *domain.Hold, actor, delegate domain.HoldActor, previous string) domain.AuditEvent {
	p := map[string]any{
		"hold_id": h.ID, "target": h.Target(), "generation": h.Generation, "state": h.State,
		"actor": actor, "origin": h.Origin,
	}
	if !delegate.IsZero() {
		p["delegate"] = delegate
	}
	if previous != "" {
		p["previous_state"] = previous
	}
	if h.TargetKind == domain.HoldTargetWorker {
		p["work_item_id"] = strings.TrimPrefix(h.TargetID, "wkr_")
	}
	return domain.AuditEvent{Type: ty, AgentID: h.TargetID, AgentName: cmp.Or(actor.Username, actor.ID), Payload: mustMarshalJSON(p)}
}

// recordHoldAudit files a worker's hold events under its work item's instance.
func (s *Service) recordHoldAudit(ctx context.Context, e domain.AuditEvent, h *domain.Hold) {
	var inst *domain.WorkflowInstance
	if h.TargetKind == domain.HoldTargetWorker {
		if item, err := s.store.GetWorkItem(ctx, strings.TrimPrefix(h.TargetID, "wkr_")); err == nil {
			e.WorkflowID = item.InstanceID
			inst, _ = s.store.GetInstance(ctx, item.InstanceID)
		}
	}
	s.recordAudit(ctx, inst, e)
	s.publishHoldChange(ctx, e, h)
}

// publishHoldChange hands a hold's state change to the event sink. Audit
// events that changed no state (a delivery update) publish nothing.
func (s *Service) publishHoldChange(ctx context.Context, e domain.AuditEvent, h *domain.Hold) {
	if s.holds.events == nil {
		return
	}
	var p struct {
		PreviousState string `json:"previous_state"`
	}
	_ = json.Unmarshal(e.Payload, &p)
	switch e.Type {
	case domain.AuditEventHoldCreated:
		p.PreviousState = ""
	case domain.AuditEventHoldReleased:
	default:
		if p.PreviousState == h.State {
			return
		}
	}
	s.holds.events.HoldStateChanged(ctx, p.PreviousState, h)
}

// WorkerNames lists every instance's runtime worker_identity and
// routing_agent: the names workers run as. Holds count them as agents
// whatever Hive says.
func (s *Service) WorkerNames(ctx context.Context) ([]string, error) {
	list, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, li := range list {
		// The list leaves out integration configs.
		inst, err := s.store.GetInstance(ctx, li.ID)
		if err != nil {
			return nil, err
		}
		cfg, ok := runtimeConfig(inst)
		if !ok {
			continue
		}
		for _, n := range cfg.WorkerIdentity {
			if n = strings.TrimSpace(n); n != "" {
				names = append(names, n)
			}
		}
		if n := strings.TrimSpace(cfg.RoutingAgent); n != "" {
			names = append(names, n)
		}
	}
	return names, nil
}

// RunsWorkers reports whether agent, by any of its names, is one that workers
// run as (WorkerNames).
func (s *Service) RunsWorkers(ctx context.Context, agent string) (bool, error) {
	workers, err := s.WorkerNames(ctx)
	if err != nil {
		return false, err
	}
	names := s.AssigneeAliases(ctx, agent)
	return slices.ContainsFunc(workers, func(w string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, w) })
	}), nil
}

// WorkerStateHeld is the WorkerInfo state of a work item whose worker has an
// open hold: Flow starts nothing for it until the hold is released.
const WorkerStateHeld = "held"

// heldError is the cause of a start that waits for a hold's release.
type heldError struct {
	target, holdID, vmID string
	paused               string // why, for a pause in Hive
}

func (e heldError) Error() string {
	if e.paused != "" {
		return e.target + " waits: " + e.paused
	}
	if e.vmID != "" {
		return e.target + " waits for VM " + e.vmID + " to stop after a paused_unconfirmed release"
	}
	if e.holdID == "" {
		return e.target + " is held"
	}
	return e.target + " is held by " + e.holdID
}

// targetHold reports whether a target has an open hold. A store error counts
// as held: nothing starts while Flow can't tell.
func (s *Service) targetHold(ctx context.Context, kind, id string) (heldError, bool) {
	h, err := s.store.ActiveHold(context.WithoutCancel(ctx), kind, id)
	switch {
	case err == nil && h != nil:
		return heldError{target: h.Target(), holdID: h.ID}, true
	case err == nil || errors.Is(err, domain.ErrNotFound):
		return s.awaitingVMStop(ctx, kind, id)
	default:
		log.Warn("hold not checked; nothing starts for the target meanwhile", "target", kind+":"+id, "err", err)
		return heldError{target: kind + ":" + id}, true
	}
}

// workerHeld reports whether a work item's worker has an open hold.
func (s *Service) workerHeld(ctx context.Context, itemID string) (heldError, bool) {
	return s.targetHold(ctx, domain.HoldTargetWorker, "wkr_"+itemID)
}

// AgentHeld reports whether a persistent agent (its Hive agent ID) has an
// open hold, and names the hold.
func (s *Service) AgentHeld(ctx context.Context, agentID string) (string, bool) {
	e, held := s.targetHold(ctx, domain.HoldTargetAgent, strings.TrimSpace(agentID))
	return e.Error(), held
}

// holdSpawn queues a start of a held worker; it waits for the release without
// a notice (people held it on purpose).
func (s *Service) holdSpawn(ctx context.Context, inst *domain.WorkflowInstance, spec domain.WorkerSpec, transitionID string, held heldError) {
	q, err := s.putQueuedSpawn(ctx, spec, held)
	if err != nil {
		log.Warn("held worker start not queued; it is lost", "work_item", spec.WorkItemID, "err", err)
		return
	}
	log.Info("worker start held", "work_item", spec.WorkItemID, "hold", held.holdID)
	s.spawnQueued(ctx, inst, q, transitionID, nil)
}

// heldQueued reports whether a queued start must wait for a hold, and moves
// q in or out of the hold wait. A leftover start (SpawnWaitStart) keeps its
// state so that it can still adopt a running worker after the release.
//
// Until Hive was asked for its pauses after a restart, every start waits, but q
// stays as it is: a hold would forget that q's notice was posted. firstPauseRead
// tries q again.
func (s *Service) heldQueued(ctx context.Context, q *domain.QueuedSpawn) bool {
	if s.pausesUnread() {
		return true
	}
	held, ok := s.startHeld(ctx, q.WorkItemID)
	switch {
	case ok && q.WaitingFor != domain.SpawnWaitHold && q.WaitingFor != domain.SpawnWaitStart:
		if q.WaitingFor == domain.SpawnWaitRuntime {
			q.Attempts = 0 // the release starts a new wait, not one for a slot
		}
		q.WaitingFor, q.LastError = domain.SpawnWaitHold, held.Error()
	case ok && q.WaitingFor == domain.SpawnWaitHold && q.LastError != held.Error():
		q.LastError = held.Error() // held for another reason now
	case !ok && q.WaitingFor == domain.SpawnWaitHold:
		q.WaitingFor, q.LastError, q.Notified = domain.SpawnWaitSlot, "", false
		q.NextRetryAt = s.workers.now().UTC()
	default:
		return ok
	}
	if err := s.store.UpdateQueuedSpawn(context.WithoutCancel(ctx), q); err != nil {
		log.Warn("queued worker start not updated", "work_item", q.WorkItemID, "err", err)
	}
	return ok
}

// holdReleased lets the next start of a released target through.
func (s *Service) holdReleased(h *domain.Hold) {
	if h.TargetKind == domain.HoldTargetWorker && s.workers != nil {
		s.letToolVMGo(strings.TrimPrefix(h.TargetID, "wkr_"))
		s.retryQueuedSpawns(spawnWake{all: true})
	}
}
