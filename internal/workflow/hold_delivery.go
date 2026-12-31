// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// EnvSpawnAttemptID is the worker's spawn attempt (#adjutant#1488). A new one
// is minted before every worker VM create. Flow never sets NEXUS_VM_ID: Nexus
// reserves it and sets it inside the VM.
const EnvSpawnAttemptID = "FLOW_SPAWN_ATTEMPT_ID"

// DefaultHoldConfirmWindow is how long a runner has to confirm quiesced
// before Flow marks a hold partial.
const DefaultHoldConfirmWindow = 30 * time.Second

// HoldVM is the Nexus VM hold API (POST/DELETE /v1/vms/{id}/hold).
type HoldVM interface {
	HoldVM(ctx context.Context, vmID string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error)
	ReleaseVM(ctx context.Context, vmID string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error)
}

// holdState is the hold delivery state of a Service.
type holdState struct {
	mu      sync.Mutex
	waiters map[string]chan struct{}
	vm      HoldVM
	window  time.Duration
	// stopPoll is the first delay of the VM-read fallback of an awaited VM
	// stop (0 means DefaultHoldStopPoll); polls is its per-target backoff.
	stopPoll time.Duration
	polls    map[string]*stopPollState
	events   HoldEventSink
	// vmLocks serializes the Nexus hold calls of each VM; see lockHoldVM.
	vmLocks map[string]*holdVMLock
}

// holdVMLock is held by whoever has put its token into ch. users counts the
// holder and everyone waiting; the last one drops the lock from the map.
type holdVMLock struct {
	ch    chan struct{}
	users int
}

// HoldEventSink gets every hold state change: previous is the state before
// it, empty for a new hold.
type HoldEventSink interface {
	HoldStateChanged(ctx context.Context, previous string, h *domain.Hold)
}

// WithHoldEvents sets where hold state changes are published (outgoing
// webhooks).
func (s *Service) WithHoldEvents(sink HoldEventSink) *Service {
	s.holds.events = sink
	return s
}

// WithHoldVM sets the Nexus VM hold client Flow delivers worker holds to.
func (s *Service) WithHoldVM(vm HoldVM) *Service {
	s.holds.vm = vm
	return s
}

// WithHoldStopPoll sets how often Flow first reads a VM whose stop it awaits
// after a paused_unconfirmed release; it backs off from there.
func (s *Service) WithHoldStopPoll(d time.Duration) *Service {
	s.holds.stopPoll = d
	return s
}

// WithHoldConfirmWindow sets how long a runner has to confirm a hold.
func (s *Service) WithHoldConfirmWindow(d time.Duration) *Service {
	s.holds.window = d
	return s
}

func holdTargetKey(kind, id string) string { return "target:" + kind + ":" + id }
func holdIDKey(id string) string           { return "hold:" + id }

// HoldChanged returns a channel closed at the next change of a target's holds
// or of one hold (key from holdTargetKey or holdIDKey). It wakes long-polls.
func (s *Service) holdChanged(key string) <-chan struct{} {
	s.holds.mu.Lock()
	defer s.holds.mu.Unlock()
	if s.holds.waiters == nil {
		s.holds.waiters = map[string]chan struct{}{}
	}
	ch, ok := s.holds.waiters[key]
	if !ok {
		ch = make(chan struct{})
		s.holds.waiters[key] = ch
	}
	return ch
}

// notifyHold wakes everyone waiting on h's target or on h.
func (s *Service) notifyHold(h *domain.Hold) {
	if h == nil {
		return
	}
	s.holds.mu.Lock()
	defer s.holds.mu.Unlock()
	for _, k := range []string{holdTargetKey(h.TargetKind, h.TargetID), holdIDKey(h.ID)} {
		if ch, ok := s.holds.waiters[k]; ok {
			close(ch)
			delete(s.holds.waiters, k)
		}
	}
}

// WaitActiveHold returns a target's open hold, waiting up to wait for one to
// open. It returns nil when none opened in time.
func (s *Service) WaitActiveHold(ctx context.Context, kind, id string, wait time.Duration) (*domain.Hold, error) {
	deadline := time.Now().Add(wait)
	for {
		changed := s.holdChanged(holdTargetKey(kind, id)) // before reading: no lost wake
		h, err := s.ActiveHold(ctx, kind, id)
		if err != nil || h != nil {
			return h, err
		}
		left := time.Until(deadline)
		if left <= 0 {
			return nil, nil
		}
		if !waitFor(ctx, changed, left) {
			return nil, ctx.Err()
		}
	}
}

// WaitHold returns hold id once its state differs from the one it had when
// called, or as it is after wait.
func (s *Service) WaitHold(ctx context.Context, id string, wait time.Duration) (*domain.Hold, error) {
	deadline := time.Now().Add(wait)
	first, err := s.store.GetHold(ctx, id)
	if err != nil {
		return nil, err
	}
	for {
		changed := s.holdChanged(holdIDKey(id))
		h, err := s.store.GetHold(ctx, id)
		if err != nil {
			return nil, err
		}
		left := time.Until(deadline)
		if h.State != first.State || left <= 0 {
			return h, nil
		}
		if !waitFor(ctx, changed, left) {
			return h, ctx.Err()
		}
	}
}

// waitFor waits for ch or d; false when ctx ended.
func waitFor(ctx context.Context, ch <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
	case <-t.C:
	case <-ctx.Done():
		return false
	}
	return true
}

// newSpawnAttemptID mints a random opaque spawn attempt ID.
func newSpawnAttemptID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return "spa_" + hex.EncodeToString(b)
}

// withSpawnAttempt gives spec a new spawn attempt.
func withSpawnAttempt(spec domain.WorkerSpec) domain.WorkerSpec {
	env := make(map[string]string, len(spec.Env)+1)
	for k, v := range spec.Env {
		env[k] = v
	}
	spec.SpawnAttemptID = newSpawnAttemptID()
	env[EnvSpawnAttemptID] = spec.SpawnAttemptID
	spec.Env = env
	return spec
}

// recordStartingAttempt makes attempt the current one of a work item's worker
// right before its VM starts, because the worker may call Flow, for example to
// run a job, before the start has returned. The attempt gets its VM ID only
// from recordWorkerAttempt, so that Nexus isn't asked to hold a VM that does
// not run yet.
func (s *Service) recordStartingAttempt(ctx context.Context, itemID, attempt string) {
	if err := s.store.PutHoldAttempt(ctx, domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_" + itemID, SpawnAttemptID: attempt, UpdatedAt: time.Now(),
	}); err != nil {
		log.Warn("hold: record starting worker attempt", "work_item", itemID, "err", err) // recordWorkerAttempt tries again
	}
}

// recordWorkerAttempt records the VM of a started worker's attempt, and
// delivers a hold placed while the VM was being created. A worker that was
// running already, for which spec has no attempt, keeps the attempt it was
// started with; that one lacks its VM if Flow never saw the start succeed.
func (s *Service) recordWorkerAttempt(ctx context.Context, spec domain.WorkerSpec, h domain.WorkerHandle) {
	a := domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_" + spec.WorkItemID,
		SpawnAttemptID: spec.SpawnAttemptID, VMID: h.VMID, UpdatedAt: time.Now(),
	}
	if a.SpawnAttemptID == "" {
		cur, err := s.CurrentHoldAttempt(ctx, a.TargetKind, a.TargetID)
		if err != nil {
			log.Warn("hold: running worker's attempt not read", "work_item", spec.WorkItemID, "err", err)
			return
		}
		if cur == nil || cur.SpawnAttemptID == "" || cur.VMID != "" {
			return
		}
		a.SpawnAttemptID = cur.SpawnAttemptID
	}
	if err := s.store.PutHoldAttempt(ctx, a); err != nil {
		log.Warn("hold: record worker attempt", "work_item", spec.WorkItemID, "err", err)
		return
	}
	open, err := s.ActiveHold(ctx, a.TargetKind, a.TargetID)
	if err != nil {
		log.Warn("hold: open hold not read; the new VM is not held in Nexus", "work_item", spec.WorkItemID, "vm", h.VMID, "err", err)
		return
	}
	if open == nil {
		return
	}
	if moved, ok := s.moveHoldToAttempt(ctx, open, &a); ok {
		go s.deliverHold(moved)
	}
}

// moveHoldToAttempt makes an open worker hold name the target's current
// attempt cur, and reports whether it changed the hold; the caller then
// delivers it. A hold can miss its VM because Flow knows a VM only once Nexus
// created it. The spawn stores the attempt and then looks for a hold; a new
// hold is stored and then looks for the attempt. So one of them always sees
// the other, and if both do, only one changes the hold.
//
// What the previous attempt's runner or VM reported says nothing about the
// new VM, so it is dropped. A hold of origin "nexus" stays with its own VM.
func (s *Service) moveHoldToAttempt(ctx context.Context, h *domain.Hold, cur *domain.HoldAttempt) (*domain.Hold, bool) {
	key := cur.Key()
	if h.TargetKind != domain.HoldTargetWorker || h.Origin == domain.HoldOriginNexus || key == "" || h.AttemptID == key {
		return h, false
	}
	var previous string
	moved := false
	updated, err := s.store.UpdateHold(ctx, h.ID, h.Generation, func(h *domain.Hold) (bool, error) {
		previous, moved = h.State, h.AttemptID != key
		if !moved {
			return false, nil
		}
		h.AttemptID, h.UpdatedAt = key, time.Now()
		h.Runner, h.VM = domain.HoldDelivery{}, domain.HoldDelivery{}
		switch h.State {
		case domain.HoldHolding, domain.HoldQuiesced, domain.HoldPausedUnconfirmed:
			h.State = domain.HoldAccepted
		}
		return true, nil
	})
	var conflict *domain.HoldConflictError
	if errors.As(err, &conflict) {
		return h, false // released meanwhile: nothing to deliver
	}
	if err != nil {
		log.Warn("hold: not moved to the worker's new VM; Nexus does not hold it", "hold", h.ID, "vm", cur.VMID, "err", err)
		return h, false
	}
	if !moved {
		return updated, false
	}
	if updated.State != previous {
		s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldUpdated, updated, domain.HoldActor{}, domain.HoldActor{}, previous), updated)
	}
	return updated, true
}

// RecordRunnerIncarnation records the runner incarnation a persistent agent
// long-polls with as its target's current attempt.
func (s *Service) RecordRunnerIncarnation(ctx context.Context, agentID, incarnation string) error {
	incarnation = strings.TrimSpace(incarnation)
	if incarnation == "" || len(incarnation) > 200 {
		return nil
	}
	if cur, err := s.store.GetHoldAttempt(ctx, domain.HoldTargetAgent, agentID); err == nil && cur.IncarnationID == incarnation {
		return nil
	}
	return s.store.PutHoldAttempt(ctx, domain.HoldAttempt{
		TargetKind: domain.HoldTargetAgent, TargetID: agentID, IncarnationID: incarnation, UpdatedAt: time.Now(),
	})
}

// CurrentHoldAttempt returns a target's current attempt, or nil.
func (s *Service) CurrentHoldAttempt(ctx context.Context, kind, id string) (*domain.HoldAttempt, error) {
	a, err := s.store.GetHoldAttempt(ctx, kind, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return a, err
}

// IsHoldRunner reports whether caller (a username or subject) is the runner
// of a hold target: one of the worker identities of the work item's instance,
// or the persistent agent itself.
func (s *Service) IsHoldRunner(ctx context.Context, kind, id string, callers ...string) bool {
	match := func(name string) bool {
		name = strings.TrimSpace(name)
		if name == "" {
			return false
		}
		for _, c := range callers {
			if c = strings.TrimSpace(c); c != "" && strings.EqualFold(c, name) {
				return true
			}
		}
		return false
	}
	switch kind {
	case domain.HoldTargetAgent:
		return match(id)
	case domain.HoldTargetWorker:
		item, err := s.store.GetWorkItem(ctx, strings.TrimPrefix(id, "wkr_"))
		if err != nil {
			return false
		}
		inst, err := s.store.GetInstance(ctx, item.InstanceID)
		if err != nil {
			return false
		}
		cfg, ok := runtimeConfig(inst)
		if !ok {
			return false
		}
		for _, n := range cfg.WorkerIdentity {
			if match(n) {
				return true
			}
		}
	}
	return false
}

// RunnerAck is a runner's workfort.adjutant.v1.RunnerControlStatus.
type RunnerAck struct {
	HoldID     string
	Generation uint32
	Attempt    string // domain.HoldAttempt.Key form
	Status     string
	Reason     string
	Detail     string
}

// ApplyRunnerAck applies a runner ack. A stale generation, a released hold or
// an attempt that isn't the target's current one is a *domain.HoldConflictError
// and changes nothing.
func (s *Service) ApplyRunnerAck(ctx context.Context, ack RunnerAck) (*domain.Hold, error) {
	h, err := s.store.GetHold(ctx, ack.HoldID)
	if err != nil {
		return nil, err
	}
	cur, err := s.CurrentHoldAttempt(ctx, h.TargetKind, h.TargetID)
	if err != nil {
		return nil, err
	}
	if ack.Generation != h.Generation {
		return nil, &domain.HoldConflictError{Code: domain.HoldConflictStaleGeneration, Hold: h}
	}
	if cur.Key() == "" || ack.Attempt != cur.Key() {
		return nil, &domain.HoldConflictError{Code: domain.HoldConflictAttemptMismatch, Hold: h}
	}
	// Before the ack counts, or moving the hold later would drop it.
	if moved, ok := s.moveHoldToAttempt(ctx, h, cur); ok {
		h = moved
		go s.deliverHold(moved)
	}
	previous := h.State
	updated, err := s.store.UpdateHold(ctx, h.ID, ack.Generation, func(h *domain.Hold) (bool, error) {
		return domain.ApplyRunnerStatus(h, ack.Status, ack.Reason, ack.Detail, time.Now())
	})
	if err != nil {
		return nil, err
	}
	if updated.State != previous || updated.Runner.Status != h.Runner.Status {
		e := holdAudit(domain.AuditEventHoldUpdated, updated, domain.HoldActor{}, domain.HoldActor{}, previous)
		e.AgentName = "runner"
		s.recordHoldAudit(ctx, e, updated)
		s.notifyHold(updated)
	}
	return updated, nil
}

// deliverHold delivers a hold that is new, or new to its attempt, to Nexus and starts the runner's confirm
// window. The runner pulls holds itself; nothing here waits for it, and the
// Nexus hold never waits for the runner.
func (s *Service) deliverHold(h *domain.Hold) {
	s.notifyHold(h) // wakes the runner's long-poll
	var wg sync.WaitGroup
	if attempt, vmID := h.AttemptID, s.holdVMID(h); s.holds.vm != nil && vmID != "" && h.Origin != domain.HoldOriginNexus {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.holdNexusVM(h, vmID, attempt)
		}()
	}
	window := s.holds.window
	if window <= 0 {
		window = DefaultHoldConfirmWindow
	}
	go func() {
		time.Sleep(window)
		s.markHoldPartial(h)
	}()
	wg.Wait()
}

// holdVMID is the VM of a worker hold's attempt.
func (s *Service) holdVMID(h *domain.Hold) string {
	if h.TargetKind != domain.HoldTargetWorker {
		return ""
	}
	if _, rest, ok := strings.Cut(h.AttemptID, "/"); ok {
		return rest
	}
	return ""
}

// holdNexusTimeout limits each Nexus VM hold call, and the store calls that
// record its answer.
const holdNexusTimeout = 30 * time.Second

// lockHoldVM waits until nobody else holds or releases vmID in Nexus. Holding
// a held VM returns its current hold, so a new hold that overtook the release
// of the last one would share its Nexus generation and be released with it.
func (s *Service) lockHoldVM(ctx context.Context, vmID string) (unlock func(), err error) {
	s.holds.mu.Lock()
	if s.holds.vmLocks == nil {
		s.holds.vmLocks = map[string]*holdVMLock{}
	}
	l := s.holds.vmLocks[vmID]
	if l == nil {
		l = &holdVMLock{ch: make(chan struct{}, 1)}
		s.holds.vmLocks[vmID] = l
	}
	l.users++
	s.holds.mu.Unlock()
	leave := func() {
		s.holds.mu.Lock()
		defer s.holds.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(s.holds.vmLocks, vmID)
		}
	}
	select {
	case l.ch <- struct{}{}:
		return func() { <-l.ch; leave() }, nil
	case <-ctx.Done():
		leave()
		return nil, ctx.Err()
	}
}

// holdNexusVM holds a hold's VM in Nexus and records the answer. A release
// that came before the answer could not release the VM, as it knew no Nexus
// generation, so the VM is released here instead. The store decides which of
// the two it is: a released hold takes no delivery update, so the generation
// it was released with, if any, is the one ReleaseHold releases.
func (s *Service) holdNexusVM(h *domain.Hold, vmID, attempt string) {
	unlock, err := s.lockHoldVM(context.Background(), vmID)
	if err != nil {
		return
	}
	defer unlock()
	callCtx, cancelCall := context.WithTimeout(context.Background(), holdNexusTimeout)
	defer cancelCall()
	vh, holdErr := s.holds.vm.HoldVM(callCtx, vmID, &nexusv1.HoldVmRequest{HoldId: h.ID, Reason: h.Reason})
	now := time.Now().UTC()
	d := domain.HoldDelivery{Status: "held", UpdatedAt: &now}
	if holdErr != nil {
		d = domain.HoldDelivery{Status: "failed", Detail: "nexus hold failed", UpdatedAt: &now}
		log.Warn("hold: nexus VM hold", "hold", h.ID, "vm", vmID, "err", holdErr)
	} else if vh != nil {
		g := vh.GetGeneration()
		d.VMGeneration = &g
	}
	// Nexus may have used up callCtx.
	ctx, cancel := context.WithTimeout(context.Background(), holdNexusTimeout)
	defer cancel()
	updated, err := s.store.UpdateHold(ctx, h.ID, h.Generation, func(h *domain.Hold) (bool, error) {
		if h.AttemptID != attempt {
			return false, nil
		}
		h.VM, h.UpdatedAt = d, now
		return true, nil
	})
	var conflict *domain.HoldConflictError
	switch {
	case err == nil:
		s.notifyHold(updated)
	case errors.As(err, &conflict) && conflict.Code == domain.HoldConflictAlreadyReleased:
		released := *conflict.Hold
		if g := released.VM.VMGeneration; released.AttemptID == attempt && g != nil && d.VMGeneration != nil && *g == *d.VMGeneration {
			return // a Nexus event had recorded the generation, so ReleaseHold releases the VM
		}
		released.AttemptID, released.VM = attempt, d
		if err := s.releaseLockedNexusVM(ctx, &released, vmID); err != nil {
			log.Warn("hold: release nexus VM hold", "hold", h.ID, "vm", vmID, "err", err)
		}
	default:
		log.Warn("hold: nexus VM hold not recorded", "hold", h.ID, "vm", vmID, "err", err)
	}
}

// markHoldPartial marks a hold partial when its runner did not confirm it in
// time.
func (s *Service) markHoldPartial(h *domain.Hold) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var previous string
	updated, err := s.store.UpdateHold(ctx, h.ID, h.Generation, func(h *domain.Hold) (bool, error) {
		previous = h.State
		if h.State != domain.HoldAccepted && h.State != domain.HoldHolding {
			return false, nil
		}
		h.State, h.UpdatedAt = domain.HoldPartial, time.Now()
		return true, nil
	})
	if err != nil || updated.State == previous {
		return
	}
	s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldUpdated, updated, domain.HoldActor{}, domain.HoldActor{}, previous), updated)
	s.notifyHold(updated)
}

// releaseNexusVM releases the Nexus hold of a released (or releasing) hold.
// It never thaws: a paused VM is stopped, and its next start is a fresh
// launch with a new attempt.
func (s *Service) releaseNexusVM(ctx context.Context, h *domain.Hold) error {
	vmID := s.holdVMID(h)
	if s.holds.vm == nil || vmID == "" {
		return nil
	}
	if h.VM.VMGeneration == nil && h.Origin != domain.HoldOriginNexus {
		return nil // Nexus confirmed no hold of this attempt yet; holdNexusVM releases it if it still does
	}
	unlock, err := s.lockHoldVM(ctx, vmID)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), holdNexusTimeout)
	defer cancel()
	return s.releaseLockedNexusVM(ctx, h, vmID)
}

// releaseLockedNexusVM is releaseNexusVM for a caller that has vmID locked.
// It leaves the VM held when the target's next hold already took over the
// same Nexus hold.
func (s *Service) releaseLockedNexusVM(ctx context.Context, h *domain.Hold, vmID string) error {
	req := &nexusv1.ReleaseVmRequest{Resume: false}
	if h.VM.VMGeneration != nil {
		req.Generation = *h.VM.VMGeneration
		next, err := s.ActiveHold(ctx, h.TargetKind, h.TargetID)
		if err != nil {
			log.Warn("hold: next hold not read; the VM is released", "hold", h.ID, "vm", vmID, "err", err)
		} else if next != nil && next.ID != h.ID && next.Origin != domain.HoldOriginNexus && s.holdVMID(next) == vmID &&
			next.VM.VMGeneration != nil && *next.VM.VMGeneration == req.Generation {
			return nil
		}
	} else if h.Origin != domain.HoldOriginNexus {
		return nil // Nexus never confirmed a hold of this attempt
	}
	if h.Origin == domain.HoldOriginNexus {
		// A pause places its own hold again once Nexus reports the release.
	} else if s.pauseKeepsVM(ctx, h, vmID, req.Generation) {
		return nil
	}
	_, err := s.holds.vm.ReleaseVM(ctx, vmID, req)
	return err
}

// NexusHoldEvent applies a Nexus VM hold event ("held", "paused",
// "released") for vmID. A hold Flow hasn't seen counts as an open hold of
// origin "nexus". It returns ErrNexusBlocked, and changes nothing, if the worker's
// node isn't approved.
func (s *Service) NexusHoldEvent(ctx context.Context, vmID, event string, vh *nexusv1.VmHold) (*domain.Hold, error) {
	a, err := s.store.HoldAttemptByVM(ctx, vmID)
	if err != nil {
		return nil, err
	}
	admitted, err := s.admitVM(ctx, a)
	if err != nil {
		return nil, err
	}
	defer admitted()
	open, err := s.ActiveHold(ctx, a.TargetKind, a.TargetID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	g := vh.GetGeneration()
	if itemID, ok := strings.CutPrefix(a.TargetID, "wkr_"); ok && a.TargetKind == domain.HoldTargetWorker {
		go s.pauseHoldEvent(itemID, vmID, event, g)
		if open == nil && s.pause.src != nil && vh.GetHoldId() == pauseHoldID(itemID) {
			return nil, nil // a pause in Hive, and no hold of the worker
		}
	}
	switch event {
	case "held", "paused":
		if open == nil {
			actor := domain.HoldActor{Username: vh.GetPrincipal(), Subject: vh.GetPrincipal(), Kind: "service"}
			h := &domain.Hold{
				ID: newID("hld"), TargetKind: a.TargetKind, TargetID: a.TargetID, State: domain.HoldAccepted,
				Actor: actor, Reason: vh.GetReason(), Origin: domain.HoldOriginNexus, AttemptID: a.Key(),
				VM: domain.HoldDelivery{Status: "held", UpdatedAt: &now, VMGeneration: &g}, CreatedAt: now, UpdatedAt: now,
			}
			stored, created, err := s.store.CreateHold(ctx, h)
			if err != nil {
				return nil, err
			}
			if created {
				s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldCreated, stored, actor, domain.HoldActor{}, ""), stored)
				s.toolVMHeld(ctx, stored)
				s.notifyHold(stored)
			}
			open = stored
		}
		if event != "paused" {
			return open, nil
		}
		previous := open.State
		updated, err := s.store.UpdateHold(ctx, open.ID, open.Generation, func(h *domain.Hold) (bool, error) {
			if h.State == domain.HoldQuiesced || h.State == domain.HoldPausedUnconfirmed {
				return false, nil
			}
			h.State, h.UpdatedAt = domain.HoldPausedUnconfirmed, now
			h.VM = domain.HoldDelivery{Status: "paused", UpdatedAt: &now, VMGeneration: &g}
			return true, nil
		})
		if err != nil {
			return nil, err
		}
		if updated.State != previous {
			s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldUpdated, updated, domain.HoldActor{}, domain.HoldActor{}, previous), updated)
			s.notifyHold(updated)
		}
		return updated, nil
	case "released":
		if open == nil || open.Origin != domain.HoldOriginNexus || (open.VM.VMGeneration != nil && *open.VM.VMGeneration != g) {
			return open, nil
		}
		actor := domain.HoldActor{Username: vh.GetPrincipal(), Subject: vh.GetPrincipal(), Kind: "service"}
		released, err := s.store.ReleaseHold(ctx, open.ID, open.Generation, actor, domain.HoldActor{}, now)
		if err != nil {
			return nil, err
		}
		s.recordHoldAudit(ctx, holdAudit(domain.AuditEventHoldReleased, released, actor, domain.HoldActor{}, open.State), released)
		s.awaitVMStop(ctx, released, open.State)
		s.notifyHold(released)
		s.holdReleased(released)
		return released, nil
	}
	return open, nil
}

// withAttemptOf gives a routing choice the spawn attempt of the start it was
// chosen for.
func withAttemptOf(choice, start domain.WorkerSpec) domain.WorkerSpec {
	if start.SpawnAttemptID == "" {
		return choice
	}
	env := make(map[string]string, len(choice.Env)+1)
	for k, v := range choice.Env {
		env[k] = v
	}
	env[EnvSpawnAttemptID] = start.SpawnAttemptID
	choice.Env, choice.SpawnAttemptID, choice.BeforeStart = env, start.SpawnAttemptID, start.BeforeStart
	return choice
}
