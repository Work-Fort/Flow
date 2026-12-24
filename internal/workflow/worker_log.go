// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// Bounds of the log saved for a worker that ended normally. They are wider
	// than those of a crash log: what went wrong in a run that did finish is
	// rarely in its last lines, and there is only one such log per item.
	lastLogTailLines = 1000
	lastLogMaxBytes  = 64 << 10

	// lastLogTimeout bounds reading that log, once before and once after the
	// worker is stopped. Both delay the removal of the worker and the start of
	// the next one.
	lastLogTimeout = 10 * time.Second
	// lastLogSettle is the wait before each read after the stop.
	lastLogSettle = time.Second
	// lastLogRetention is how long that log is kept once its item is closed.
	lastLogRetention     = 7 * 24 * time.Hour
	lastLogPruneInterval = time.Hour
)

// workerStopTimeout bounds a stop. Nexus answers up to 5 seconds after it
// killed the worker; the rest is for slow answers and for unreachable nodes
// tried before the worker's own.
func workerStopTimeout(grace time.Duration) time.Duration { return grace + 20*time.Second }

const logReasonUnsupported = "the runtime does not provide worker logs"

// How a worker whose log Flow saved came to its end.
const (
	WorkerEndedCrashed  = "crashed"
	WorkerEndedNormally = "normal"
)

// SavedLogInfo describes the log Flow saved of an item's latest worker.
type SavedLogInfo struct {
	Available bool `json:"available"`
	// WorkerEnded is crashed or normal.
	WorkerEnded string     `json:"worker_ended"`
	SavedAt     *time.Time `json:"saved_at,omitempty"`
	// Error says why no log was saved.
	Error string `json:"error,omitempty"`

	tail string
}

// latestSavedLog returns the saved log of the item's latest worker, or nil if
// there is no record of one. It never returns that of an earlier worker.
func (s *Service) latestSavedLog(ctx context.Context, itemID string, h *workerHistory) (*SavedLogInfo, error) {
	if h != nil && h.crashed {
		var p deathPayload
		if err := json.Unmarshal(h.death.Payload, &p); err != nil {
			return nil, fmt.Errorf("read crash log of %s: %w", itemID, err)
		}
		return &SavedLogInfo{Available: p.LogTail != "", WorkerEnded: WorkerEndedCrashed, SavedAt: p.LogSavedAt, Error: p.LogError, tail: p.LogTail}, nil
	}
	l, err := s.store.GetWorkerLog(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// Without a spawn event (audit retention) there is no newer worker.
	if h != nil && h.spawned != nil && h.spawned.ID != l.SpawnEventID {
		return nil, nil
	}
	info := &SavedLogInfo{Available: l.Tail != "", WorkerEnded: WorkerEndedNormally, Error: l.Error, tail: l.Tail}
	if info.Available {
		info.SavedAt = timePtr(l.SavedAt)
	}
	return info, nil
}

// stopAndSaveLog stops a worker that is about to be removed and saves the end of
// its log. It reads the log before the stop, in case that is the last chance, and
// again afterwards, to include what the worker printed while it was stopping. It
// is best effort and takes at most 2*lastLogTimeout + stopTimeout: a failure is
// recorded with the log or logged, never returned. A crashed worker has stopped
// already, and its log is in its death record. If the teardown is an operator's
// stop, the worker gets longer to end, and it is recorded whether it saved its
// unpushed work.
//
// The exit that the stop causes is not a crash: the liveness checks skip items
// with a teardown on record, which exists from before the stop until the worker
// is removed, also across a restart of Flow.
func (s *Service) stopAndSaveLog(ctx context.Context, inst *domain.WorkflowInstance, rec *domain.WorkerTeardown) {
	w := s.workers
	hist, err := s.workerHistories(ctx, rec.InstanceID)
	if err != nil {
		log.Warn("worker log not saved: audit history", "work_item", rec.WorkItemID, "err", err)
		return
	}
	h := hist[rec.WorkItemID]
	if h != nil && h.crashed {
		if err := s.store.DeleteWorkerLog(ctx, rec.WorkItemID); err != nil {
			log.Warn("log of an earlier worker not removed", "work_item", rec.WorkItemID, "err", err)
		}
		return
	}
	if h == nil || h.spawned == nil {
		return // there was no worker
	}
	if w.inspector == nil {
		s.storeLastLog(ctx, rec.WorkItemID, h.spawned.ID, logRead{problem: logReasonUnsupported})
		return
	}

	readCtx, cancel := context.WithTimeout(ctx, w.lastLogTimeout)
	before := s.readLastLog(readCtx, rec)
	cancel()
	s.storeLastLog(ctx, rec.WorkItemID, h.spawned.ID, before)
	if w.stopper == nil {
		return
	}

	grace, saved := domain.WorkerStopGrace, func(error) {}
	if rec.SaveWork {
		grace, saved = w.saveGrace, s.watchWorkSave(ctx, inst, rec)
	}
	stopCtx, cancel := context.WithTimeout(ctx, w.stopTimeout(grace))
	err = w.stopper.StopWorker(stopCtx, rec.WorkItemID, rec.NodeURL, grace)
	cancel()
	if errors.Is(err, domain.ErrNotFound) {
		return
	}
	if err != nil {
		// It may have stopped all the same, so the log is still worth a look.
		log.Warn("worker not stopped before its removal; its last output may be missing", "work_item", rec.WorkItemID, "err", err)
	}
	saved(err)
	s.storeLastLog(ctx, rec.WorkItemID, h.spawned.ID, s.settledLog(ctx, rec))
}

// readLastLog reads the end of a worker's log.
func (s *Service) readLastLog(ctx context.Context, rec *domain.WorkerTeardown) logRead {
	r := s.readWorkerLogs(ctx, rec.WorkItemID, rec.NodeURL, lastLogTailLines, lastLogMaxBytes)
	if r.tail == "" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.problem = s.workers.lastLogTimeoutReason()
	}
	return r
}

// settledLog reads the log of a worker that has just stopped. Its last lines can
// arrive a moment after the stop, so it waits before each read and reads until
// nothing changes any more, for at most lastLogTimeout.
func (s *Service) settledLog(ctx context.Context, rec *domain.WorkerTeardown) logRead {
	w := s.workers
	ctx, cancel := context.WithTimeout(ctx, w.lastLogTimeout)
	defer cancel()
	best := logRead{problem: w.lastLogTimeoutReason()}
	var prev *logRead
	for {
		select {
		case <-ctx.Done():
			return best
		case <-time.After(w.lastLogSettle):
		}
		r := s.readLastLog(ctx, rec)
		if r.complete() || best.tail == "" {
			best = r
		}
		if prev != nil && r == *prev {
			return best
		}
		prev = &r
	}
}

func (w *workerState) lastLogTimeoutReason() string {
	return fmt.Sprintf("the runtime did not return the log within %s", w.lastLogTimeout)
}

// storeLastLog stores what was read of a worker's log. A failed read never
// replaces what is stored of the same worker, and neither does an incomplete one,
// unless that is nothing.
func (s *Service) storeLastLog(ctx context.Context, itemID, spawnID string, r logRead) {
	w := s.workers
	l := &domain.WorkerLog{WorkItemID: itemID, SpawnEventID: spawnID, Tail: r.tail, SavedAt: w.now()}
	if !r.complete() {
		old, err := s.store.GetWorkerLog(ctx, itemID)
		if err == nil && old.SpawnEventID == spawnID && (old.Tail != "" || r.tail == "") {
			return
		}
	}
	if l.Tail == "" {
		if tail, at := w.savedTail(itemID, spawnID); tail != "" {
			l.Tail, l.SavedAt = tail, at
		} else {
			l.Error = r.problem
			log.Info("no log saved yet of a finished worker", "work_item", itemID, "reason", l.Error)
		}
	}
	if err := s.store.PutWorkerLog(ctx, l); err != nil {
		log.Warn("worker log not saved", "work_item", itemID, "err", err)
	}
}

// pruneLastLogs deletes the logs of items closed longer than lastLogRetention
// ago, at most once per lastLogPruneInterval. Only the reconciler calls it.
func (s *Service) pruneLastLogs(ctx context.Context) {
	w := s.workers
	now := w.now()
	if !w.lastLogsPruned.IsZero() && now.Sub(w.lastLogsPruned) < lastLogPruneInterval {
		return
	}
	w.lastLogsPruned = now
	n, err := s.store.PruneWorkerLogs(ctx, now.Add(-lastLogRetention))
	if err != nil {
		log.Warn("worker logs of closed items not deleted", "err", err)
	} else if n > 0 {
		log.Info("deleted worker logs of closed items", "count", n)
	}
}
