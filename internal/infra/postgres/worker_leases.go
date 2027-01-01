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

// GrantWorkerLease implements domain.WorkerLeaseStore.
func (s *Store) GrantWorkerLease(ctx context.Context, l *domain.WorkerLease) error {
	if !l.Complete() {
		return fmt.Errorf("%w: a worker lease needs an attempt, work item, agent, node, drive and end", domain.ErrValidation)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("grant worker lease: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	at := domain.NormalizeTimestamp(l.GrantedAt)
	if _, err := tx.ExecContext(ctx, `UPDATE worker_leases SET ended_at = $1 WHERE work_item_id = $2 AND attempt_id <> $3 AND ended_at IS NULL`,
		at, l.WorkItemID, l.AttemptID); err != nil {
		return fmt.Errorf("end earlier worker leases: %w", err)
	}
	var generation int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO worker_leases (attempt_id, work_item_id, agent_id, generation, node_id, secrets_drive_id, granted_at, expires_at)
		VALUES ($1, $2, $3, 1, $4, $5, $6, $7)
		ON CONFLICT (attempt_id) DO UPDATE SET agent_id = excluded.agent_id, generation = worker_leases.generation + 1,
			node_id = excluded.node_id, secrets_drive_id = excluded.secrets_drive_id,
			granted_at = excluded.granted_at, expires_at = excluded.expires_at, ended_at = NULL
		WHERE worker_leases.work_item_id = excluded.work_item_id
		RETURNING generation`,
		l.AttemptID, l.WorkItemID, l.AgentID, l.NodeID, l.SecretsDriveID, at, domain.NormalizeTimestamp(l.ExpiresAt)).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: the worker attempt belongs to another work item", domain.ErrValidation)
	}
	if err != nil {
		return fmt.Errorf("grant worker lease: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("grant worker lease: %w", err)
	}
	l.Generation = uint64(generation)
	return nil
}

// EndWorkerLeases implements domain.WorkerLeaseStore.
func (s *Store) EndWorkerLeases(ctx context.Context, workItemID string, at time.Time) error {
	if _, err := s.db.ExecContext(ctx, `UPDATE worker_leases SET ended_at = $1 WHERE work_item_id = $2 AND ended_at IS NULL`,
		domain.NormalizeTimestamp(at), workItemID); err != nil {
		return fmt.Errorf("end worker leases: %w", err)
	}
	return nil
}

// RenewWorkerLease implements domain.WorkerLeaseStore.
func (s *Store) RenewWorkerLease(ctx context.Context, workItemID string, renewBefore, until time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE worker_leases SET expires_at = $1 WHERE work_item_id = $2 AND ended_at IS NULL AND expires_at < $3`,
		domain.NormalizeTimestamp(until), workItemID, domain.NormalizeTimestamp(renewBefore))
	if err != nil {
		return false, fmt.Errorf("renew worker lease: %w", err)
	}
	rows, err := res.RowsAffected()
	return rows > 0, err
}

// GetWorkerLease implements domain.WorkerLeaseStore.
func (s *Store) GetWorkerLease(ctx context.Context, attemptID string) (*domain.WorkerLease, error) {
	var l domain.WorkerLease
	var generation int64
	var ended sql.NullTime
	err := s.db.QueryRowContext(ctx, `
		SELECT attempt_id, work_item_id, agent_id, generation, node_id, secrets_drive_id, granted_at, expires_at, ended_at,
			EXISTS (SELECT 1 FROM worker_teardowns t WHERE t.work_item_id = worker_leases.work_item_id)
		FROM worker_leases WHERE attempt_id = $1`, attemptID).Scan(&l.AttemptID, &l.WorkItemID, &l.AgentID, &generation,
		&l.NodeID, &l.SecretsDriveID, &l.GrantedAt, &l.ExpiresAt, &ended, &l.StopRequested)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker lease", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker lease: %w", err)
	}
	l.Generation, l.GrantedAt, l.ExpiresAt = uint64(generation), l.GrantedAt.UTC(), l.ExpiresAt.UTC()
	if ended.Valid {
		at := ended.Time.UTC()
		l.EndedAt = &at
	}
	return &l, nil
}
