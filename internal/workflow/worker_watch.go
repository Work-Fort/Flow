// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// workerHeartbeatInterval is the least time between two heartbeats of
	// one worker, whether or not the first one succeeded.
	workerHeartbeatInterval = 5 * time.Minute
	// workerHeartbeatTimeout bounds a heartbeat, and separately the log
	// read that goes with it.
	workerHeartbeatTimeout = 15 * time.Second
	// workerReasonWait is how long a vanished worker's death waits for the
	// runtime event that says why. Nexus publishes it only after the VM is
	// gone, so the sweep can notice first.
	workerReasonWait = time.Minute
)

// workerWatch is what Flow remembers in memory about one worker generation
// while it runs. Its fields are guarded by workerState.mu.
type workerWatch struct {
	spawnID string

	beatAt  time.Time // last heartbeat attempt
	beating bool
	tail    string // log tail saved with a heartbeat
	tailAt  time.Time

	event        *domain.WorkerEvent // exited or reaped, as reported by the runtime
	missingSince time.Time           // when the worker was first found gone, or preempted

	preempted bool                      // the runtime said that the host was taken away
	receipt   *domain.CheckpointReceipt // for the worker's unpushed work, if one came

	limitReported bool // the quota service was told that its account ran out
}

// watch returns the watch of a worker generation, replacing that of an older
// one. Call with w.mu held.
func (w *workerState) watch(itemID, spawnID string) *workerWatch {
	wt := w.watches[itemID]
	if wt == nil || wt.spawnID != spawnID {
		wt = &workerWatch{spawnID: spawnID}
		w.watches[itemID] = wt
	}
	return wt
}

func (w *workerState) dropWatch(itemID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.watches, itemID)
}

// noteEvent remembers a runtime event until the worker's death is handled,
// so it is not lost when it arrives while the worker cannot be checked. A
// reaped event replaces an exited one, never the other way round.
func (w *workerState) noteEvent(itemID, spawnID string, ev domain.WorkerEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wt := w.watch(itemID, spawnID)
	if wt.event == nil || wt.event.Type != domain.WorkerEventReaped {
		wt.event = &ev
	}
	wt.preempted = wt.preempted || ev.Preempted()
	if ev.Checkpoint != nil {
		wt.receipt = ev.Checkpoint
	}
}

// knownPreemption returns whether the runtime said that the worker's host was taken
// away, and the receipt that came with any event about the worker.
func (w *workerState) knownPreemption(itemID, spawnID string) (bool, *domain.CheckpointReceipt) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wt := w.watch(itemID, spawnID)
	return wt.preempted, wt.receipt
}

// knownEvent returns the remembered runtime event, or nil.
func (w *workerState) knownEvent(itemID, spawnID string) *domain.WorkerEvent {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.watch(itemID, spawnID).event
}

// firstLimitReport reports whether the used-up account of a worker generation
// has not been reported yet, and marks it as reported.
func (w *workerState) firstLimitReport(itemID, spawnID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	wt := w.watch(itemID, spawnID)
	first := !wt.limitReported
	wt.limitReported = true
	return first
}

// savedTail returns the log tail saved with the last heartbeat, if any.
func (w *workerState) savedTail(itemID, spawnID string) (string, time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wt := w.watch(itemID, spawnID)
	return wt.tail, wt.tailAt
}

// awaitReason reports whether the death of a vanished or preempted worker should
// wait for the runtime event with the reason, or with the checkpoint receipt.
// Without an event source, or without a periodic sweep to come back to it, there
// is nothing to wait for.
func (w *workerState) awaitReason(itemID, spawnID string) bool {
	if w.watcher == nil || w.livenessInterval <= 0 {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	wt := w.watch(itemID, spawnID)
	if wt.event != nil && !wt.event.Announced() {
		return false
	}
	if wt.missingSince.IsZero() {
		wt.missingSince = w.now()
	}
	return w.now().Sub(wt.missingSince) < workerReasonWait
}

// inSpawnGrace reports whether a worker was spawned so recently that the sweep
// should not judge it yet. A runtime event about the worker ends the grace.
func (w *workerState) inSpawnGrace(itemID string, spawned *domain.AuditEvent) bool {
	return w.knownEvent(itemID, spawned.ID) == nil && w.now().Sub(spawned.OccurredAt) < w.spawnGrace
}

// sparedByGrace reports whether the spawn grace protects a worker that was
// found dead or missing (the zero status). It does not protect one that exited
// with a code on a runtime without events, because only the sweep can notice
// that.
func (w *workerState) sparedByGrace(itemID string, spawned *domain.AuditEvent, st domain.WorkerStatus) bool {
	exited := w.watcher == nil && domain.WorkerStateDead(st.State) && st.LastExitCode != nil
	return !exited && w.inSpawnGrace(itemID, spawned)
}

// eventMatchesSpawn reports whether a runtime event names the VM a
// worker_spawned event recorded.
func eventMatchesSpawn(ev *domain.WorkerEvent, spawned *domain.AuditEvent) bool {
	vmName, vmID := spawnedVM(spawned)
	if ev.VMID != "" && vmID != "" {
		return ev.VMID == vmID
	}
	return ev.VMName != "" && ev.VMName == vmName
}

// eventIsStale reports whether a runtime event is about an earlier VM of the
// same work item. Worker VMs of one item share a name, but not an ID.
func eventIsStale(ev *domain.WorkerEvent, spawned *domain.AuditEvent) bool {
	_, vmID := spawnedVM(spawned)
	return ev.VMID != "" && vmID != "" && ev.VMID != vmID
}

func spawnedVM(spawned *domain.AuditEvent) (name, id string) {
	var p struct {
		VMName string `json:"vm_name"`
		VMID   string `json:"vm_id"`
	}
	_ = json.Unmarshal(spawned.Payload, &p)
	return p.VMName, p.VMID
}

// heartbeatWorker tells the runtime that a running worker is still needed, so
// its idle limit does not remove a worker that is busy but quiet, and saves
// the worker's log tail in case it vanishes later. It returns at once: the
// requests run in the background, at most one round per worker at a time and
// one per workerHeartbeatInterval. Failures never affect the worker.
func (s *Service) heartbeatWorker(ctx context.Context, st domain.WorkerStatus, itemID, spawnID string) {
	w := s.workers
	if w.heartbeater == nil || st.State != domain.WorkerStateRunning {
		return
	}
	w.mu.Lock()
	wt := w.watch(itemID, spawnID)
	now := w.now()
	if wt.beating || (!wt.beatAt.IsZero() && now.Sub(wt.beatAt) < workerHeartbeatInterval) {
		w.mu.Unlock()
		return
	}
	wt.beating, wt.beatAt = true, now
	w.mu.Unlock()

	run := func() {
		s.sendHeartbeat(ctx, st, itemID)
		tail := s.heartbeatTail(ctx, itemID, st.Node)
		w.mu.Lock()
		defer w.mu.Unlock()
		wt.beating = false
		if tail != "" {
			wt.tail, wt.tailAt = tail, w.now().UTC()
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

func (s *Service) sendHeartbeat(ctx context.Context, st domain.WorkerStatus, itemID string) {
	ctx, cancel := context.WithTimeout(ctx, workerHeartbeatTimeout)
	defer cancel()
	err := s.workers.heartbeater.HeartbeatWorker(ctx, st)
	switch {
	case err == nil:
	case errors.Is(err, domain.ErrWorkerHeartbeatUnsupported):
		log.Debug("worker heartbeat skipped", "work_item", itemID, "err", err)
	default:
		log.Warn("worker heartbeat failed; the runtime may remove the worker as idle", "work_item", itemID, "err", err)
	}
}

func (s *Service) heartbeatTail(ctx context.Context, itemID, node string) string {
	ctx, cancel := context.WithTimeout(ctx, workerHeartbeatTimeout)
	defer cancel()
	tail, reason := s.snapshotWorkerLogs(ctx, itemID, node, crashLogTailLines, crashLogMaxBytes)
	if tail == "" {
		log.Debug("worker log tail not saved", "work_item", itemID, "reason", reason)
	}
	return tail
}

// chatReason is an exit reason as it may appear in chat: shortened, and
// without the name of the node the worker ran on.
func chatReason(reason, node string) string {
	if u, err := url.Parse(node); err == nil && u.Hostname() != "" {
		names := []string{node, u.Host, u.Hostname()}
		if net.ParseIP(u.Hostname()) == nil {
			short, _, _ := strings.Cut(u.Hostname(), ".")
			names = append(names, short)
		}
		for _, n := range names {
			reason = regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(n)+`\b`).ReplaceAllLiteralString(reason, "(node)")
		}
	}
	return truncate(reason, 200)
}
