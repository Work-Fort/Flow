// SPDX-License-Identifier: Apache-2.0
package sqlite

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
	if _, err := tx.ExecContext(ctx, `UPDATE worker_runs SET outcome = ?, ended_at = ? WHERE work_item_id = ? AND ended_at IS NULL`,
		string(domain.WorkerRunUnknown), at, r.WorkItemID); err != nil {
		return fmt.Errorf("end earlier worker run: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO worker_runs (id, work_item_id, instance_id, project_id, team_id, vm_id, spawned_at, model, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.ID, r.WorkItemID, r.InstanceID, r.ProjectID, r.TeamID, r.VMID, at, r.Model, string(domain.WorkerRunRunning)); err != nil {
		return fmt.Errorf("add worker run: %w", err)
	}
	return tx.Commit()
}

func (s *Store) EndWorkerRun(ctx context.Context, workItemID string, end domain.WorkerRunEnd) error {
	if end.EndedAt == nil {
		return fmt.Errorf("%w: a worker run needs an end time", domain.ErrValidation)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE worker_runs SET outcome = ?, ended_at = ?, ended_by = ?, transition_id = ?, exit_code = ?, reason = ?
		WHERE work_item_id = ? AND ended_at IS NULL`,
		string(end.Outcome), domain.NormalizeTimestamp(*end.EndedAt), end.EndedBy, end.TransitionID, end.ExitCode, end.Reason, workItemID)
	if err != nil {
		return fmt.Errorf("end worker run: %w", err)
	}
	return nil
}

func (s *Store) ListWorkerRuns(ctx context.Context, workItemID string) ([]*domain.WorkerRun, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, work_item_id, instance_id, project_id, team_id, vm_id, spawned_at, model, outcome, ended_at, ended_by, transition_id, exit_code, reason
		FROM worker_runs WHERE work_item_id = ? ORDER BY spawned_at, id`, workItemID)
	if err != nil {
		return nil, fmt.Errorf("list worker runs: %w", err)
	}
	defer rows.Close()
	out := []*domain.WorkerRun{}
	for rows.Next() {
		var r domain.WorkerRun
		var ended sql.NullTime
		if err := rows.Scan(&r.ID, &r.WorkItemID, &r.InstanceID, &r.ProjectID, &r.TeamID, &r.VMID, &r.SpawnedAt, &r.Model, &r.Outcome, &ended, &r.EndedBy, &r.TransitionID, &r.ExitCode, &r.Reason); err != nil {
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
