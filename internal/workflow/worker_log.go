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

	// lastLogTimeout bounds reading that log, which delays the removal of the
	// worker and the start of the next one.
	lastLogTimeout = 10 * time.Second

	// lastLogRetention is how long that log is kept once its item is closed.
	lastLogRetention     = 7 * 24 * time.Hour
	lastLogPruneInterval = time.Hour
)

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

// saveLastLog saves the end of a worker's log before the worker is removed. It
// is best effort: a failure is recorded with the log, never returned. The log
// of a crashed worker is in its death record already.
func (s *Service) saveLastLog(ctx context.Context, rec *domain.WorkerTeardown) {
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

	l := &domain.WorkerLog{WorkItemID: rec.WorkItemID, SpawnEventID: h.spawned.ID, Error: logReasonUnsupported}
	if w.inspector != nil {
		readCtx, cancel := context.WithTimeout(ctx, w.lastLogTimeout)
		l.Tail, l.Error = s.snapshotWorkerLogs(readCtx, rec.WorkItemID, rec.NodeURL, lastLogTailLines, lastLogMaxBytes)
		if l.Tail == "" && errors.Is(readCtx.Err(), context.DeadlineExceeded) {
			l.Error = fmt.Sprintf("the runtime did not return the log within %s", w.lastLogTimeout)
		}
		cancel()
	}
	l.SavedAt = w.now()
	if l.Tail == "" {
		// The worker may have been removed before, with its log saved then.
		if old, err := s.store.GetWorkerLog(ctx, rec.WorkItemID); err == nil && old.SpawnEventID == l.SpawnEventID {
			return
		}
		if tail, at := w.savedTail(rec.WorkItemID, l.SpawnEventID); tail != "" {
			l.Tail, l.SavedAt, l.Error = tail, at, ""
		} else {
			log.Info("no log saved of a finished worker", "work_item", rec.WorkItemID, "reason", l.Error)
		}
	}
	if err := s.store.PutWorkerLog(ctx, l); err != nil {
		log.Warn("worker log not saved", "work_item", rec.WorkItemID, "err", err)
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
