// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Hive's pauses of the Fort and of teams. While one covers an instance, no worker of it
// starts. An immediate one also holds the VMs of its running workers. That hold is kept
// apart from the holds that people place on single workers (holds.go): each ends on its
// own, and a VM is only released once neither is left.

const (
	// fleetPauseReadTimeout bounds one read of Hive's pauses. Starts wait for the first.
	fleetPauseReadTimeout = 10 * time.Second
	// fleetPauseRetry is the least and fleetPauseMaxRetry the longest wait before Hive is
	// asked again after an error.
	fleetPauseRetry    = time.Second
	fleetPauseMaxRetry = 30 * time.Second
	// pauseHoldInterval is how often holds that could not be placed or released are
	// tried again.
	pauseHoldInterval = 15 * time.Second
	// pauseTeamTTL is how long the Hive ID of a team is used without asking again.
	pauseTeamTTL = 30 * time.Second
)

// errTeamNotInHive: Hive's team directory was read and doesn't have the team.
var errTeamNotInHive = errors.New("Hive doesn't know the team of the instance")

// fleetPauseState is what a Service knows about Hive's pauses. Everything is zero, and
// nothing is ever paused, without a source.
type fleetPauseState struct {
	src domain.FleetPauseSource

	mu sync.Mutex
	// cur is nil until the pauses are known, from the store or from Hive.
	cur *domain.FleetPause
	// done is the revision up to which stops were acted on, nil if there was none.
	done *uint64
	// reading is open while the first read since the start runs. Until then nothing
	// starts, as a pause may be new.
	reading chan struct{}
	teams   map[string]pauseTeam // by what the instance has

	wake  chan struct{} // of the loop that places and releases holds
	sync  sync.Mutex    // held by a pass of it
	store sync.Mutex    // held while the pauses are stored
	locks sync.Map      // work item ID -> *sync.Mutex, before a VM's lock
}

type pauseTeam struct {
	id   string // "" if Hive doesn't know the team
	read time.Time
}

// WithFleetPause makes the workers follow Hive's pauses, which PrepareFleetPause and
// then RunFleetPause start.
func (s *Service) WithFleetPause(src domain.FleetPauseSource) *Service {
	s.pause.src, s.pause.wake = src, make(chan struct{}, 1)
	return s
}

// PrepareFleetPause loads the pauses that Flow knew before it stopped, and lets nothing
// start until RunFleetPause asked Hive. It must run before anything starts workers.
func (s *Service) PrepareFleetPause(ctx context.Context) {
	p := &s.pause
	if p.src == nil {
		return
	}
	s.loadFleetPause(ctx)
	p.mu.Lock()
	p.reading = make(chan struct{})
	p.mu.Unlock()
}

// RunFleetPause follows Hive's pauses until ctx ends.
func (s *Service) RunFleetPause(ctx context.Context) {
	if s.pause.src == nil {
		return
	}
	go s.runPauseHolds(ctx)
	s.watchFleetPause(ctx)
}

func (s *Service) loadFleetPause(ctx context.Context) {
	last, err := s.store.GetFleetPause(ctx)
	if err != nil {
		if !errors.Is(err, domain.ErrNotFound) {
			log.Warn("last known pauses not read", "err", err)
		}
		return
	}
	s.pause.mu.Lock()
	defer s.pause.mu.Unlock()
	s.pause.cur, s.pause.done = last, last.StopsDone
}

// pausesUnread reports whether Hive was not asked for its pauses yet since Flow started.
func (s *Service) pausesUnread() bool {
	s.pause.mu.Lock()
	defer s.pause.mu.Unlock()
	return s.pause.reading != nil
}

// awaitFleetPause waits until Hive was asked for its pauses once.
func (s *Service) awaitFleetPause(ctx context.Context) {
	s.pause.mu.Lock()
	reading := s.pause.reading
	s.pause.mu.Unlock()
	if reading == nil {
		return
	}
	select {
	case <-reading:
	case <-ctx.Done():
	}
}

// watchFleetPause follows Hive's pauses. While Hive can't be asked, the last known ones
// stay.
func (s *Service) watchFleetPause(ctx context.Context) {
	retry, failing := fleetPauseRetry, false
	for ctx.Err() == nil {
		readCtx, cancel := context.WithTimeout(ctx, fleetPauseReadTimeout)
		snap, err := s.pause.src.ReadFleetPause(readCtx)
		cancel()
		if err == nil {
			s.observeFleetPause(ctx, *snap)
		}
		s.firstPauseRead()
		for err == nil && ctx.Err() == nil {
			retry = fleetPauseRetry
			if failing {
				failing = false
				log.Info("Hive's pauses are read again")
			}
			asked := time.Now()
			after := snap.Revision
			var next *domain.FleetPause
			if next, err = s.pause.src.WatchFleetPause(ctx, after); err == nil && next != nil {
				snap = next
				s.observeFleetPause(ctx, *snap)
			}
			if err == nil && snap.Revision == after && time.Since(asked) < fleetPauseRetry {
				sleepCtx(ctx, fleetPauseRetry) // Hive didn't wait
			}
		}
		if ctx.Err() != nil {
			return
		}
		if !failing {
			failing = true
			log.Warn("Hive's pauses can't be read; the last known ones stay", "err", err)
		}
		sleepCtx(ctx, retry)
		retry = min(2*retry, fleetPauseMaxRetry)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// firstPauseRead lets the starts through that waited for the first read.
func (s *Service) firstPauseRead() {
	p := &s.pause
	p.mu.Lock()
	reading := p.reading
	p.reading = nil
	p.mu.Unlock()
	if reading != nil {
		close(reading)
		s.RetryWorkerStarts()
	}
}

// observeFleetPause makes snap the current pauses. New starts follow it at once; the
// VMs of running workers follow in runPauseHolds.
func (s *Service) observeFleetPause(ctx context.Context, snap domain.FleetPause) {
	p := &s.pause
	p.mu.Lock()
	prev := p.cur
	p.cur = &snap
	p.mu.Unlock()
	if prev == nil || prev.Revision != snap.Revision {
		log.Info("Hive's pauses changed", "revision", snap.Revision, "fort_paused", snap.Fort.Paused, "teams_paused", len(snap.Teams))
	}
	s.storeFleetPause(ctx) // before anything is held: a restart must not forget the pause
	s.wakePauseHolds()
	if prev == nil || !resumed(*prev, snap) {
		return
	}
	s.RetryWorkerStarts()
	// Items that were ready or unblocked during the pause were passed over.
	s.autoStart.wg.Go(func() { s.RunAutoStart(ctx) })
}

// storeFleetPause stores the current pauses, which count after a restart until Hive
// answers.
func (s *Service) storeFleetPause(ctx context.Context) {
	p := &s.pause
	p.store.Lock()
	defer p.store.Unlock()
	p.mu.Lock()
	now := *p.cur
	now.StopsDone = p.done
	p.mu.Unlock()
	if err := s.store.PutFleetPause(context.WithoutCancel(ctx), now); err != nil {
		log.Warn("pauses in Hive not stored", "revision", now.Revision, "err", err)
	}
}

// resumed reports whether a scope that was paused in prev no longer is in next.
func resumed(prev, next domain.FleetPause) bool {
	if prev.Fort.Paused && !next.Fort.Paused {
		return true
	}
	for id := range prev.Teams {
		if !next.Teams[id].Paused {
			return true
		}
	}
	return false
}

// instancePause returns the pause that covers an instance: that of the Fort and that of
// its team. With an error it is that of the Fort, as the team's isn't known.
func (s *Service) instancePause(ctx context.Context, inst *domain.WorkflowInstance) (domain.AgentPauseState, error) {
	p := &s.pause
	if p.src == nil {
		return domain.AgentPauseState{}, nil
	}
	p.mu.Lock()
	cur, reading := p.cur, p.reading != nil
	p.mu.Unlock()
	var st domain.AgentPauseState
	if cur != nil {
		st = cur.Fort
	}
	if reading {
		st = st.Combine(domain.AgentPauseState{Paused: true, Mode: domain.AgentPauseAfterTurn, Reason: "Hive's pauses are being read"})
	}
	if cur == nil || len(cur.Teams) == 0 || inst.TeamID == "" {
		return st, nil
	}
	team, err := s.pauseTeamID(ctx, inst.TeamID)
	if err != nil {
		return st, err
	}
	return st.Combine(cur.Teams[team]), nil
}

// pauseTeamID returns the Hive ID of a team that an instance may name by its slug, or ""
// if Hive doesn't have it. While Hive doesn't answer, the last answer counts.
func (s *Service) pauseTeamID(ctx context.Context, team string) (string, error) {
	p := &s.pause
	p.mu.Lock()
	known, ok := p.teams[team]
	p.mu.Unlock()
	if ok && time.Since(known.read) < pauseTeamTTL {
		return known.id, nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), teamLookupTimeout)
	defer cancel()
	id, err := HiveTeamID(ctx, s.teamDirectory, team)
	if errors.Is(err, errTeamNotInHive) {
		id, err = "", nil
	}
	if err != nil {
		if ok {
			return known.id, nil
		}
		return "", err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.teams == nil {
		p.teams = map[string]pauseTeam{}
	}
	p.teams[team] = pauseTeam{id: id, read: time.Now()}
	return id, nil
}

// itemPause is instancePause for the instance of a work item.
func (s *Service) itemPause(ctx context.Context, itemID string) (domain.AgentPauseState, error) {
	if s.pause.src == nil {
		return domain.AgentPauseState{}, nil
	}
	ctx = context.WithoutCancel(ctx)
	item, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return domain.AgentPauseState{}, err
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return domain.AgentPauseState{}, err
	}
	return s.instancePause(ctx, inst)
}

// startsPaused reports whether no worker of an instance may start now. If Flow can't
// tell, none does.
func (s *Service) startsPaused(ctx context.Context, inst *domain.WorkflowInstance) bool {
	st, err := s.instancePause(ctx, inst)
	if err != nil {
		log.Warn("pause of the instance's team not checked; nothing starts for it meanwhile", "instance", inst.ID, "err", err)
	}
	return err != nil || st.Paused
}

// startPaused is startsPaused for a work item, with the cause.
func (s *Service) startPaused(ctx context.Context, itemID string) (heldError, bool) {
	st, err := s.itemPause(ctx, itemID)
	held := heldError{target: domain.WorkerHoldTarget(itemID)}
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return heldError{}, false // the item is gone, which the start finds out itself
	case err != nil:
		log.Warn("pause not checked; the worker doesn't start meanwhile", "work_item", itemID, "err", err)
		held.paused = "Flow can't tell whether its team is paused"
	case st.Paused:
		held.paused = "paused in Hive"
		if st.Reason != "" {
			held.paused += ": " + st.Reason
		}
	default:
		return heldError{}, false
	}
	return held, true
}

// startHeld reports whether a worker may not start now, because it is held or because
// of a pause in Hive.
func (s *Service) startHeld(ctx context.Context, itemID string) (heldError, bool) {
	if held, ok := s.workerHeld(ctx, itemID); ok {
		return held, true
	}
	return s.startPaused(ctx, itemID)
}

// vmsPaused reports whether a pause holds the VMs of an item's worker, or is about to. A
// pause that was immediate at first does so until it ends.
func (s *Service) vmsPaused(ctx context.Context, itemID string) bool {
	st, err := s.itemPause(ctx, itemID)
	if st.Immediate() {
		return true
	}
	if s.pause.src == nil || err == nil && !st.Paused {
		return false
	}
	_, err = s.store.GetWorkerPauseHold(context.WithoutCancel(ctx), itemID)
	return err == nil
}

// pauseHoldPrefix starts the hold ID that Nexus gets for a pause.
const pauseHoldPrefix = "hps_"

func pauseHoldID(itemID string) string { return pauseHoldPrefix + itemID }

// runPauseHolds places and releases the holds of pauses when they change, and tries
// again what failed.
func (s *Service) runPauseHolds(ctx context.Context) {
	s.awaitFleetPause(ctx)
	t := time.NewTicker(pauseHoldInterval)
	defer t.Stop()
	for ctx.Err() == nil {
		s.SyncPauseHolds(ctx)
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-s.pause.wake:
		}
	}
}

// SyncPauseHolds makes the VMs of all running workers follow the current pauses.
func (s *Service) SyncPauseHolds(ctx context.Context) {
	p := &s.pause
	p.sync.Lock()
	defer p.sync.Unlock()
	p.mu.Lock()
	cur, done := p.cur, p.done
	p.mu.Unlock()
	if cur == nil || s.workers == nil {
		return
	}
	since := cur.Revision // a stop from before Flow followed the pauses is over
	if done != nil {
		since = min(*done, cur.Revision) // lower if Hive was set up anew
	}
	items := map[string]bool{}
	recs, err := s.store.ListWorkerPauseHolds(ctx)
	if err != nil {
		log.Warn("workers held by a pause not listed; Flow tries again", "err", err)
		return
	}
	for _, r := range recs {
		items[r.WorkItemID] = true
	}
	ok := true
	if needsStop(*cur, since) {
		running, err := s.stoppedWorkers(ctx, since)
		if err != nil {
			log.Warn("workers to hold for a pause not all found; Flow tries again", "err", err)
			ok = false
		}
		for _, id := range running {
			items[id] = true
		}
	}
	// At once: an emergency stop must not wait for one node after the other.
	var wg sync.WaitGroup
	var mu sync.Mutex
	for id := range items {
		wg.Go(func() {
			if err := s.syncPauseHold(ctx, id, since); err != nil {
				log.Warn("worker's VMs don't follow the pause yet; Flow tries again", "work_item", id, "err", err)
				mu.Lock()
				defer mu.Unlock()
				ok = false
			}
		})
	}
	wg.Wait()
	if !ok || done != nil && *done == cur.Revision {
		return
	}
	p.mu.Lock()
	p.done = &cur.Revision
	p.mu.Unlock()
	s.storeFleetPause(ctx)
}

// needsStop reports whether a scope is stopped, or was since a revision.
func needsStop(p domain.FleetPause, since uint64) bool {
	hit := func(st domain.AgentPauseState) bool { return st.Immediate() || st.LastStopRevision > since }
	return hit(p.Fort) || slices.ContainsFunc(slices.Collect(maps.Values(p.Teams)), hit)
}

// stoppedWorkers returns the items with a running worker that a stop covers.
func (s *Service) stoppedWorkers(ctx context.Context, since uint64) ([]string, error) {
	instances, err := s.loadInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	var out []string
	var errs []error
	for _, inst := range instances {
		if _, ok := runtimeConfig(inst); !ok {
			continue
		}
		st, err := s.instancePause(ctx, inst)
		if err != nil {
			errs = append(errs, fmt.Errorf("instance %s: %w", inst.ID, err))
		}
		if !st.Immediate() && st.LastStopRevision <= since {
			continue
		}
		hist, err := s.workerHistories(ctx, inst.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("instance %s: %w", inst.ID, err))
			continue
		}
		for id, h := range hist {
			if h.up {
				out = append(out, id)
			}
		}
	}
	return out, errors.Join(errs...)
}

// lockPauseHold serializes the changes of an item's pause hold.
func (s *Service) lockPauseHold(itemID string) func() {
	mu, _ := s.pause.locks.LoadOrStore(itemID, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

func (s *Service) pauseHold(ctx context.Context, itemID string) (*domain.WorkerPauseHold, error) {
	rec, err := s.store.GetWorkerPauseHold(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return rec, err
}

// syncPauseHold makes the VMs of one worker follow the current pause. Stops up to the
// revision since were acted on.
func (s *Service) syncPauseHold(ctx context.Context, itemID string, since uint64) error {
	ctx = context.WithoutCancel(ctx)
	defer s.lockPauseHold(itemID)()
	rec, err := s.pauseHold(ctx, itemID)
	if err != nil {
		return err
	}
	st, err := s.itemPause(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) && rec != nil {
		st, err = domain.AgentPauseState{}, nil // the item is gone
	}
	if err != nil && !st.Immediate() {
		return err
	}
	stopped := st.LastStopRevision > since
	switch {
	case !st.Paused && rec != nil:
		return s.releasePauseHold(ctx, rec)
	case !st.Paused && stopped:
		s.cutToolVM(ctx, itemID)
		return nil
	case !st.Paused || rec == nil && !st.Immediate() && !stopped:
		return nil
	}
	return s.placePauseHold(ctx, itemID, rec, st)
}

// placePauseHold holds the worker's VM and its tool VM. rec is nil for a new hold.
func (s *Service) placePauseHold(ctx context.Context, itemID string, rec *domain.WorkerPauseHold, st domain.AgentPauseState) error {
	a, err := s.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_"+itemID)
	if err != nil {
		return err
	}
	vmID := ""
	if a != nil {
		vmID = a.VMID
	}
	if rec == nil || rec.VMID != vmID {
		isNew := rec == nil
		rec = &domain.WorkerPauseHold{WorkItemID: itemID, VMID: vmID, CreatedAt: time.Now().UTC()}
		if err := s.store.PutWorkerPauseHold(ctx, *rec); err != nil {
			return err
		}
		if isNew {
			s.auditPauseHold(ctx, domain.AuditEventWorkerPauseHeld, rec, st.Reason)
		}
		s.holdToolVM(ctx, itemID)
	}
	if rec.VMGeneration != nil || s.holds.vm == nil || rec.VMID == "" {
		return nil
	}
	unlock, err := s.lockHoldVM(ctx, rec.VMID)
	if err != nil {
		return err
	}
	defer unlock()
	callCtx, cancel := context.WithTimeout(ctx, holdNexusTimeout)
	defer cancel()
	vh, err := s.holds.vm.HoldVM(callCtx, rec.VMID, &nexusv1.HoldVmRequest{HoldId: pauseHoldID(itemID), Reason: st.Reason})
	if errors.Is(err, domain.ErrNotFound) {
		return nil // the VM is gone; the worker's end is noticed elsewhere
	}
	if err != nil {
		return fmt.Errorf("hold the worker's VM: %w", err)
	}
	g := vh.GetGeneration()
	rec.VMGeneration, rec.NexusHoldID = &g, vh.GetHoldId()
	return s.store.PutWorkerPauseHold(ctx, *rec)
}

// releasePauseHold ends the hold that a pause placed. A VM that is held for another
// reason, too, stays held.
func (s *Service) releasePauseHold(ctx context.Context, rec *domain.WorkerPauseHold) error {
	if rec.VMID != "" && s.holds.vm != nil {
		unlock, err := s.lockHoldVM(ctx, rec.VMID)
		if err != nil {
			return err
		}
		defer unlock()
		// The other hold may have been released meanwhile, and left the VM to this one.
		if rec, err = s.pauseHold(ctx, rec.WorkItemID); err != nil || rec == nil {
			return err
		}
	}
	if rec.VMGeneration != nil && s.holds.vm != nil {
		kept, err := s.leaveVMHeld(ctx, rec)
		if err != nil {
			return err
		}
		if !kept {
			if rec.VMPaused {
				s.awaitPausedVMStop(ctx, rec)
			}
			callCtx, cancel := context.WithTimeout(ctx, holdNexusTimeout)
			defer cancel()
			_, err := s.holds.vm.ReleaseVM(callCtx, rec.VMID, &nexusv1.ReleaseVmRequest{Generation: *rec.VMGeneration})
			// Gone, or no longer held by this hold.
			if err != nil && !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrInvalidState) {
				return fmt.Errorf("release the worker's VM: %w", err)
			}
		}
	}
	if err := s.store.DeleteWorkerPauseHold(ctx, rec.WorkItemID); err != nil {
		return err
	}
	s.auditPauseHold(ctx, domain.AuditEventWorkerPauseReleased, rec, "")
	s.letToolVMGo(rec.WorkItemID)
	return nil
}

// leaveVMHeld reports whether the VM of a pause that ended stays held in Nexus, for an
// open hold of the worker or for somebody else's. The caller has the VM locked.
func (s *Service) leaveVMHeld(ctx context.Context, rec *domain.WorkerPauseHold) (bool, error) {
	open, err := s.ActiveHold(ctx, domain.HoldTargetWorker, "wkr_"+rec.WorkItemID)
	if err != nil {
		return false, err
	}
	if open == nil || s.holdVMID(open) != rec.VMID {
		if id := rec.NexusHoldID; id != "" && id != pauseHoldID(rec.WorkItemID) {
			if _, err := s.store.GetHold(ctx, id); errors.Is(err, domain.ErrNotFound) {
				return true, nil // somebody held it directly in Nexus
			} else if err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if open.Origin == domain.HoldOriginNexus {
		return true, nil
	}
	// It takes over the Nexus hold, whose generation it needs for its own release.
	now := time.Now().UTC()
	_, err = s.store.UpdateHold(ctx, open.ID, open.Generation, func(h *domain.Hold) (bool, error) {
		h.VM, h.UpdatedAt = domain.HoldDelivery{Status: "held", UpdatedAt: &now, VMGeneration: rec.VMGeneration}, now
		if rec.VMPaused && h.State != domain.HoldQuiesced {
			h.State, h.VM.Status = domain.HoldPausedUnconfirmed, "paused"
		}
		return true, nil
	})
	if errors.Is(err, domain.ErrHoldConflict) {
		return false, nil // released just now
	}
	return err == nil, err
}

// pauseKeepsVM reports whether a pause still holds the VM of a worker whose own hold,
// with the Nexus generation g, is released. The caller has the VM locked.
func (s *Service) pauseKeepsVM(ctx context.Context, h *domain.Hold, vmID string, g uint32) bool {
	if s.pause.src == nil || h.TargetKind != domain.HoldTargetWorker {
		return false
	}
	rec, err := s.pauseHold(ctx, strings.TrimPrefix(h.TargetID, "wkr_"))
	if err != nil {
		log.Warn("pause of a released worker not read; its VM stays held", "hold", h.ID, "vm", vmID, "err", err)
		return true
	}
	if rec == nil || rec.VMID != vmID {
		return false
	}
	if rec.VMGeneration == nil || *rec.VMGeneration != g {
		rec.VMGeneration, rec.NexusHoldID = &g, h.ID
		if err := s.store.PutWorkerPauseHold(ctx, *rec); err != nil {
			log.Warn("pause hold not updated", "work_item", rec.WorkItemID, "vm", vmID, "err", err)
		}
	}
	return true
}

// pauseHoldEvent follows a Nexus event about a VM that a pause holds: a VM that was
// frozen stops with the release, and one that somebody released is held again.
func (s *Service) pauseHoldEvent(itemID, vmID, event string, g uint32) {
	if s.pause.src == nil || event == "held" {
		return
	}
	ctx := context.Background()
	changed := func() bool {
		defer s.lockPauseHold(itemID)()
		rec, err := s.pauseHold(ctx, itemID)
		if err != nil || rec == nil || rec.VMID != vmID || rec.VMGeneration == nil || *rec.VMGeneration != g {
			return false
		}
		if event == "paused" {
			rec.VMPaused = true
		} else {
			rec.VMGeneration, rec.NexusHoldID = nil, ""
		}
		if err := s.store.PutWorkerPauseHold(ctx, *rec); err != nil {
			log.Warn("pause hold not updated", "work_item", itemID, "vm", vmID, "err", err)
			return false
		}
		return event != "paused"
	}()
	if changed {
		s.wakePauseHolds()
	}
}

func (s *Service) wakePauseHolds() {
	select {
	case s.pause.wake <- struct{}{}:
	default:
	}
}

// awaitPausedVMStop is awaitVMStop for a VM that was frozen while a pause held it.
func (s *Service) awaitPausedVMStop(ctx context.Context, rec *domain.WorkerPauseHold) {
	a, err := s.CurrentHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_"+rec.WorkItemID)
	if err != nil || a == nil || a.VMID != rec.VMID || a.AwaitStop {
		return
	}
	a.AwaitStop, a.UpdatedAt = true, time.Now()
	if err := s.store.PutHoldAttempt(ctx, *a); err != nil {
		log.Warn("pause: VM stop not awaited", "work_item", rec.WorkItemID, "vm", rec.VMID, "err", err)
	}
}

// pauseStartedWorker holds the VMs of a worker that started while a stop came.
func (s *Service) pauseStartedWorker(itemID string) {
	if s.pause.src != nil && s.vmsPaused(context.Background(), itemID) {
		s.wakePauseHolds()
	}
}

// cutToolVM ends what runs in a worker's tool VM after a stop that is over already: its
// exec tokens end and it starts afresh, with its workspace.
func (s *Service) cutToolVM(ctx context.Context, itemID string) {
	s.toolVMOp(ctx, itemID, func(ctx context.Context, node string) {
		err := s.workers.toolVMs.HoldToolVM(ctx, itemID, node, pauseHoldID(itemID), "stopped in Hive")
		if err != nil && !errors.Is(err, domain.ErrNotFound) {
			log.Warn("tool VM not stopped after a stop in Hive", "work_item", itemID, "err", err)
		}
		if _, held := s.workerHeld(ctx, itemID); held || s.vmsPaused(ctx, itemID) {
			return
		}
		if err := s.releaseToolVM(ctx, itemID, node); err != nil {
			log.Warn("tool VM is still held after a stop in Hive; the worker's next call for it tries again", "work_item", itemID, "err", err)
		}
	})
}

func (s *Service) auditPauseHold(ctx context.Context, typ domain.AuditEventType, rec *domain.WorkerPauseHold, reason string) {
	item, err := s.store.GetWorkItem(ctx, rec.WorkItemID)
	if err != nil {
		return
	}
	inst, _ := s.store.GetInstance(ctx, item.InstanceID)
	payload := map[string]any{"work_item_id": rec.WorkItemID, "vm_id": rec.VMID}
	if reason != "" {
		payload["reason"] = reason
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{Type: typ, WorkflowID: item.InstanceID, Payload: mustMarshalJSON(payload)})
}
