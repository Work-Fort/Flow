// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// awaitVMStop makes a released paused_unconfirmed worker hold wait for its
// VM to stop: Flow never thaws such a VM, it lets Nexus stop it and starts
// nothing for the target until Nexus reports the VM stopped. It runs before
// the release lets queued starts through.
func (s *Service) awaitVMStop(ctx context.Context, h *domain.Hold, previous string) {
	if previous != domain.HoldPausedUnconfirmed || h.TargetKind != domain.HoldTargetWorker {
		return
	}
	ctx = context.WithoutCancel(ctx)
	a, err := s.store.GetHoldAttempt(ctx, h.TargetKind, h.TargetID)
	if err != nil {
		log.Warn("hold: VM stop not awaited", "hold", h.ID, "err", err)
		return
	}
	if a.VMID == "" || a.Key() != h.AttemptID || a.AwaitStop {
		return // a newer attempt runs already, or there is no VM to wait for
	}
	a.AwaitStop, a.UpdatedAt = true, time.Now()
	if err := s.store.PutHoldAttempt(ctx, *a); err != nil {
		log.Warn("hold: VM stop not awaited", "hold", h.ID, "err", err)
		return
	}
	log.Info("hold released from paused_unconfirmed; next start waits for the VM to stop", "target", h.Target(), "vm", a.VMID)
}

// NexusVMStopped records that Nexus reports vmID stopped or deleted. A
// target that waited for it after a paused_unconfirmed release may start
// again, with a new spawn attempt. It returns ErrNexusBlocked, and changes nothing,
// if the worker's node isn't approved; RunHoldStopPoller asks the node once it is.
func (s *Service) NexusVMStopped(ctx context.Context, vmID string) error {
	if vmID == "" {
		return nil
	}
	a, err := s.store.HoldAttemptByVM(ctx, vmID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !a.AwaitStop || a.VMID != vmID {
		return nil
	}
	release, err := s.admitVM(ctx, a)
	if err != nil {
		return err
	}
	defer release()
	a.AwaitStop, a.UpdatedAt = false, time.Now()
	if err := s.store.PutHoldAttempt(ctx, *a); err != nil {
		return err
	}
	log.Info("hold: VM stopped; the target may start again", "target", a.TargetKind+":"+a.TargetID, "vm", vmID)
	if a.TargetKind == domain.HoldTargetWorker && s.workers != nil {
		s.retryQueuedSpawns(spawnWake{all: true})
	}
	return nil
}

// awaitingVMStop reports whether a target waits for its VM to stop after a
// paused_unconfirmed release. A store error counts as waiting.
func (s *Service) awaitingVMStop(ctx context.Context, kind, id string) (heldError, bool) {
	if kind != domain.HoldTargetWorker {
		return heldError{}, false
	}
	a, err := s.store.GetHoldAttempt(context.WithoutCancel(ctx), kind, id)
	switch {
	case err == nil && a.AwaitStop:
		return heldError{target: kind + ":" + id, vmID: a.VMID}, true
	case err == nil || errors.Is(err, domain.ErrNotFound):
		return heldError{}, false
	default:
		log.Warn("hold attempt not checked; nothing starts for the target meanwhile", "target", kind+":"+id, "err", err)
		return heldError{target: kind + ":" + id}, true
	}
}

// DefaultHoldStopPoll is the first delay of the VM-read fallback of an
// awaited VM stop. The delay doubles up to maxHoldStopPoll.
const (
	DefaultHoldStopPoll = 15 * time.Second
	maxHoldStopPoll     = 2 * time.Minute
	stopPollWarnEvery   = time.Minute
)

// stopPollState is the backoff of one target's VM reads.
type stopPollState struct {
	vmID     string
	next     time.Time
	delay    time.Duration
	lastWarn time.Time
}

func (s *Service) holdStopPoll() (first, maxDelay time.Duration) {
	first = s.holds.stopPoll
	if first <= 0 {
		first = DefaultHoldStopPoll
	}
	return first, max(first, min(maxHoldStopPoll, 8*first))
}

// RunHoldStopPoller is the fallback for VM stop events that never reach
// Flow: while a target waits for its VM to stop after a paused_unconfirmed
// release, it reads the VM from Nexus, with a backoff per target. A stopped,
// deleted or missing VM ends the wait like a Nexus stop event.
func (s *Service) RunHoldStopPoller(ctx context.Context) {
	if s.workers == nil || s.workers.inspector == nil {
		return
	}
	first, _ := s.holdStopPoll()
	t := time.NewTicker(first / 2)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.PollAwaitedVMStops(ctx, now)
		}
	}
}

// PollAwaitedVMStops reads the VM of every target whose wait is due.
func (s *Service) PollAwaitedVMStops(ctx context.Context, now time.Time) {
	if s.workers == nil || s.workers.inspector == nil {
		return
	}
	waiting, err := s.store.ListHoldAttemptsAwaitingStop(ctx)
	if err != nil {
		log.Warn("hold: attempts awaiting a VM stop not listed", "err", err)
		return
	}
	first, maxDelay := s.holdStopPoll()
	live := make(map[string]bool, len(waiting))
	for _, a := range waiting {
		if a.TargetKind != domain.HoldTargetWorker || a.VMID == "" {
			continue
		}
		key := a.TargetKind + ":" + a.TargetID
		live[key] = true
		s.holds.mu.Lock()
		if s.holds.polls == nil {
			s.holds.polls = map[string]*stopPollState{}
		}
		st := s.holds.polls[key]
		if st == nil || st.vmID != a.VMID {
			st = &stopPollState{vmID: a.VMID}
			s.holds.polls[key] = st
		}
		due := !now.Before(st.next)
		s.holds.mu.Unlock()
		if !due {
			continue
		}
		stopped, err := s.vmStopped(ctx, a)
		s.holds.mu.Lock()
		st.delay = min(max(first, 2*st.delay), maxDelay)
		st.next = now.Add(st.delay)
		warn := err != nil && now.Sub(st.lastWarn) >= stopPollWarnEvery
		if warn {
			st.lastWarn = now
		}
		s.holds.mu.Unlock()
		if warn {
			log.Warn("hold: VM not read; the target keeps waiting for it to stop", "target", key, "vm", a.VMID, "err", err)
		}
		if stopped {
			if err := s.NexusVMStopped(ctx, a.VMID); err != nil {
				log.Warn("hold: VM stop not recorded", "target", key, "vm", a.VMID, "err", err)
				continue
			}
			live[key] = false
		}
	}
	s.holds.mu.Lock()
	for key := range s.holds.polls {
		if !live[key] {
			delete(s.holds.polls, key)
		}
	}
	s.holds.mu.Unlock()
}

// vmStopped reads a waiting worker's VM from Nexus. A missing VM, or one
// that is no longer the awaited VM, counts as stopped.
func (s *Service) vmStopped(ctx context.Context, a domain.HoldAttempt) (bool, error) {
	itemID := strings.TrimPrefix(a.TargetID, "wkr_")
	node := ""
	if item, _, _, cfg, _, err := s.itemWorkerContext(ctx, itemID); err == nil {
		node = s.workerNode(ctx, item, cfg, nil)
	}
	st, err := s.workers.inspector.InspectWorker(ctx, itemID, node)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return true, nil
	case err != nil:
		return false, err
	case st.VMID != "" && st.VMID != a.VMID:
		return true, nil
	}
	switch st.State {
	case "stopped", "deleted", "exited", "crashed":
		return true, nil
	}
	return false, nil
}
