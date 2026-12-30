// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

func (s *Store) AddWorkerRun(ctx context.Context, r *domain.WorkerRun) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("add worker run: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	at := domain.NormalizeTimestamp(r.SpawnedAt)
	if _, err := tx.ExecContext(ctx, `UPDATE worker_runs SET outcome = $1, ended_at = $2 WHERE work_item_id = $3 AND id <> $4 AND ended_at IS NULL`,
		string(domain.WorkerRunUnknown), at, r.WorkItemID, r.ID); err != nil {
		return fmt.Errorf("end earlier worker run: %w", err)
	}
	outcome := domain.WorkerRunRunning
	if r.Outcome == domain.WorkerRunPending {
		outcome = domain.WorkerRunPending
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO worker_runs (id, work_item_id, instance_id, project_id, team_id, vm_id, spawned_at, model, outcome, node_url)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		ON CONFLICT (id) DO UPDATE SET vm_id = excluded.vm_id, model = excluded.model, node_url = excluded.node_url,
			spawned_at = CASE WHEN worker_runs.ended_at IS NULL THEN excluded.spawned_at ELSE worker_runs.spawned_at END,
			outcome = CASE WHEN worker_runs.ended_at IS NULL THEN excluded.outcome ELSE worker_runs.outcome END
		WHERE excluded.outcome <> 'pending'`,
		r.ID, r.WorkItemID, r.InstanceID, r.ProjectID, r.TeamID, r.VMID, at, r.Model, string(outcome), r.NodeURL); err != nil {
		return fmt.Errorf("add worker run: %w", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT project_id, team_id FROM worker_runs WHERE id = $1`, r.ID).Scan(&r.ProjectID, &r.TeamID); err != nil {
		return fmt.Errorf("read worker run: %w", err)
	}
	return tx.Commit()
}

func (s *Store) SetWorkerRunNode(ctx context.Context, runID, nodeURL string) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE worker_runs SET node_url = $1 WHERE id = $2`, nodeURL, runID); err != nil {
		return fmt.Errorf("set the node of worker run: %w", err)
	}
	return nil
}

func (s *Store) EndWorkerRun(ctx context.Context, workItemID string, end domain.WorkerRunEnd) error {
	if end.EndedAt == nil {
		return fmt.Errorf("%w: a worker run needs an end time", domain.ErrValidation)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE worker_runs SET outcome = $1, ended_at = $2, ended_by = $3, transition_id = $4, exit_code = $5, reason = $6
		WHERE work_item_id = $7 AND ended_at IS NULL`,
		string(end.Outcome), domain.NormalizeTimestamp(*end.EndedAt), end.EndedBy, end.TransitionID, end.ExitCode, end.Reason, workItemID)
	if err != nil {
		return fmt.Errorf("end worker run: %w", err)
	}
	return nil
}

func (s *Store) ListWorkerRuns(ctx context.Context, workItemID string) ([]*domain.WorkerRun, error) {
	return s.listWorkerRuns(ctx, `work_item_id = $1`, workItemID)
}

// ListOpenWorkerRuns implements domain.WorkerRunStore.
func (s *Store) ListOpenWorkerRuns(ctx context.Context) ([]*domain.WorkerRun, error) {
	return s.listWorkerRuns(ctx, `ended_at IS NULL`)
}

func (s *Store) listWorkerRuns(ctx context.Context, where string, args ...any) ([]*domain.WorkerRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_item_id, instance_id, project_id, team_id, vm_id, spawned_at, model, outcome, ended_at, ended_by, transition_id, exit_code, reason, node_url
		FROM worker_runs WHERE `+where+` ORDER BY spawned_at, id`, args...)
	if err != nil {
		return nil, fmt.Errorf("list worker runs: %w", err)
	}
	defer rows.Close()
	out := []*domain.WorkerRun{}
	for rows.Next() {
		var r domain.WorkerRun
		var ended sql.NullTime
		if err := rows.Scan(&r.ID, &r.WorkItemID, &r.InstanceID, &r.ProjectID, &r.TeamID, &r.VMID, &r.SpawnedAt, &r.Model, &r.Outcome, &ended, &r.EndedBy, &r.TransitionID, &r.ExitCode, &r.Reason, &r.NodeURL); err != nil {
			return nil, fmt.Errorf("scan worker run: %w", err)
		}
		r.SpawnedAt = r.SpawnedAt.UTC()
		if ended.Valid {
			at := ended.Time.UTC()
			r.EndedAt = &at
		}
		out = append(out, &r)
	}
	return out, rows.Err()
}
