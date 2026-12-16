// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (s *Store) PutWorkerLog(ctx context.Context, l *domain.WorkerLog) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO worker_logs (work_item_id, spawn_event_id, log_tail, log_error, saved_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (work_item_id) DO UPDATE SET
			spawn_event_id = excluded.spawn_event_id, log_tail = excluded.log_tail,
			log_error = excluded.log_error, saved_at = excluded.saved_at`,
		l.WorkItemID, l.SpawnEventID, l.Tail, l.Error, domain.NormalizeTimestamp(l.SavedAt))
	if err != nil {
		return fmt.Errorf("put worker log: %w", err)
	}
	return nil
}

func (s *Store) GetWorkerLog(ctx context.Context, workItemID string) (*domain.WorkerLog, error) {
	l := domain.WorkerLog{WorkItemID: workItemID}
	err := s.db.QueryRowContext(ctx,
		`SELECT spawn_event_id, log_tail, log_error, saved_at FROM worker_logs WHERE work_item_id = $1`, workItemID,
	).Scan(&l.SpawnEventID, &l.Tail, &l.Error, &l.SavedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker log of work_item %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker log: %w", err)
	}
	return &l, nil
}

func (s *Store) DeleteWorkerLog(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_logs WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete worker log: %w", err)
	}
	return nil
}

func (s *Store) PruneWorkerLogs(ctx context.Context, closedBefore time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `
		DELETE FROM worker_logs WHERE work_item_id IN (
			SELECT w.id FROM work_items w
			WHERE w.id IN (SELECT work_item_id FROM worker_logs)
			  AND NOT EXISTS (SELECT 1 FROM transitions t WHERE t.from_step_id = w.current_step_id)
			  AND COALESCE((SELECT MAX(h.timestamp) FROM transition_history h WHERE h.work_item_id = w.id), w.updated_at) < $1
		)`, closedBefore.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune worker logs: %w", err)
	}
	return res.RowsAffected()
}
