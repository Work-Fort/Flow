// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

const teardownCols = "work_item_id, instance_id, node_url, token, attempts, last_error, next_retry_at, wedged, keep_workspace, save_work"

// PutWorkerTeardown inserts or replaces the record for a work item.
func (s *Store) PutWorkerTeardown(ctx context.Context, t *domain.WorkerTeardown) error {
	return putWorkerTeardown(ctx, s.db, t)
}

// PutWorkerTeardownDropStart is PutWorkerTeardown that also deletes the item's
// queued start, in one transaction.
func (s *Store) PutWorkerTeardownDropStart(ctx context.Context, t *domain.WorkerTeardown) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin worker teardown: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := putWorkerTeardown(ctx, tx, t); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM worker_spawn_queue WHERE work_item_id = $1`, t.WorkItemID); err != nil {
		return fmt.Errorf("delete queued spawn: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit worker teardown: %w", err)
	}
	return nil
}

func putWorkerTeardown(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, t *domain.WorkerTeardown) error {
	_, err := db.ExecContext(ctx, `
		INSERT INTO worker_teardowns (`+teardownCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (work_item_id) DO UPDATE SET
			instance_id = excluded.instance_id, node_url = excluded.node_url,
			token = excluded.token, attempts = excluded.attempts,
			last_error = excluded.last_error, next_retry_at = excluded.next_retry_at,
			wedged = excluded.wedged, keep_workspace = excluded.keep_workspace, save_work = excluded.save_work`,
		t.WorkItemID, t.InstanceID, t.NodeURL, t.Token, t.Attempts, t.LastError, t.NextRetryAt.UTC(), t.Wedged, t.KeepWorkspace, t.SaveWork)
	if err != nil {
		return fmt.Errorf("put worker teardown: %w", err)
	}
	return nil
}

func scanWorkerTeardown(row interface{ Scan(...any) error }) (*domain.WorkerTeardown, error) {
	var t domain.WorkerTeardown
	err := row.Scan(&t.WorkItemID, &t.InstanceID, &t.NodeURL, &t.Token, &t.Attempts, &t.LastError, &t.NextRetryAt, &t.Wedged, &t.KeepWorkspace, &t.SaveWork)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// GetWorkerTeardown returns the outstanding teardown for a work item.
func (s *Store) GetWorkerTeardown(ctx context.Context, workItemID string) (*domain.WorkerTeardown, error) {
	t, err := scanWorkerTeardown(s.db.QueryRowContext(ctx,
		`SELECT `+teardownCols+` FROM worker_teardowns WHERE work_item_id = $1`, workItemID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker teardown %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker teardown: %w", err)
	}
	return t, nil
}

// ListPendingWorkerTeardowns returns the records that are not wedged.
func (s *Store) ListPendingWorkerTeardowns(ctx context.Context) ([]*domain.WorkerTeardown, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+teardownCols+` FROM worker_teardowns WHERE NOT wedged ORDER BY next_retry_at`)
	if err != nil {
		return nil, fmt.Errorf("list worker teardowns: %w", err)
	}
	defer rows.Close()
	var out []*domain.WorkerTeardown
	for rows.Next() {
		t, err := scanWorkerTeardown(rows)
		if err != nil {
			return nil, fmt.Errorf("scan worker teardown: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// UpdateWorkerTeardown records an attempt, if the token still matches.
func (s *Store) UpdateWorkerTeardown(ctx context.Context, t *domain.WorkerTeardown) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE worker_teardowns SET attempts = $1, last_error = $2, next_retry_at = $3, wedged = $4
		WHERE work_item_id = $5 AND token = $6`,
		t.Attempts, t.LastError, t.NextRetryAt.UTC(), t.Wedged, t.WorkItemID, t.Token)
	if err != nil {
		return fmt.Errorf("update worker teardown: %w", err)
	}
	return nil
}

// DeleteWorkerTeardown removes the record, if the token still matches.
func (s *Store) DeleteWorkerTeardown(ctx context.Context, workItemID, token string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM worker_teardowns WHERE work_item_id = $1 AND token = $2`, workItemID, token)
	if err != nil {
		return fmt.Errorf("delete worker teardown: %w", err)
	}
	return nil
}
