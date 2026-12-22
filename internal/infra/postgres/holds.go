// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const holdColumns = `id, target_kind, target_id, generation, state, actor, delegate, reason, attempt_id,
	runner_delivery, vm_delivery, origin, created_at, updated_at, released_at, released_by, released_delegate`

func holdJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func scanHold(row interface{ Scan(...any) error }) (*domain.Hold, error) {
	var h domain.Hold
	var gen int64
	var actor, delegate, runner, vm, relBy, relDelegate string
	var released sql.NullTime
	if err := row.Scan(&h.ID, &h.TargetKind, &h.TargetID, &gen, &h.State, &actor, &delegate, &h.Reason, &h.AttemptID,
		&runner, &vm, &h.Origin, &h.CreatedAt, &h.UpdatedAt, &released, &relBy, &relDelegate); err != nil {
		return nil, err
	}
	h.Generation = uint32(gen)
	for _, f := range []struct {
		s string
		v any
	}{{actor, &h.Actor}, {delegate, &h.Delegate}, {runner, &h.Runner}, {vm, &h.VM}, {relBy, &h.ReleasedBy}, {relDelegate, &h.ReleasedDelegate}} {
		if err := json.Unmarshal([]byte(f.s), f.v); err != nil {
			return nil, fmt.Errorf("decode hold %s: %w", h.ID, err)
		}
	}
	if released.Valid {
		t := released.Time.UTC()
		h.ReleasedAt = &t
	}
	h.CreatedAt, h.UpdatedAt = h.CreatedAt.UTC(), h.UpdatedAt.UTC()
	return &h, nil
}

func getHold(ctx context.Context, db queryer, where string, args ...any) (*domain.Hold, error) {
	h, err := scanHold(db.QueryRowContext(ctx, `SELECT `+holdColumns+` FROM holds WHERE `+where, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: hold", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get hold: %w", err)
	}
	return h, nil
}

// CreateHold implements domain.HoldStore.
func (s *Store) CreateHold(ctx context.Context, h *domain.Hold) (*domain.Hold, bool, error) {
	for range 3 {
		stored, created, err := s.createHold(ctx, h)
		if err == nil || !isUniqueViolation(err) {
			return stored, created, err
		}
		// A concurrent create won: answer with its hold.
	}
	return nil, false, fmt.Errorf("create hold: %w", domain.ErrInvalidState)
}

func (s *Store) createHold(ctx context.Context, h *domain.Hold) (*domain.Hold, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, fmt.Errorf("create hold: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	open, err := getHold(ctx, tx, `target_kind = $1 AND target_id = $2 AND state <> 'released'`, h.TargetKind, h.TargetID)
	if err == nil {
		return open, false, nil
	}
	if !errors.Is(err, domain.ErrNotFound) {
		return nil, false, err
	}
	var last int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation), 0) FROM holds WHERE target_kind = $1 AND target_id = $2`,
		h.TargetKind, h.TargetID).Scan(&last); err != nil {
		return nil, false, fmt.Errorf("create hold: %w", err)
	}
	n := *h
	n.Generation = uint32(last + 1)
	n.CreatedAt = domain.NormalizeTimestamp(n.CreatedAt)
	n.UpdatedAt = n.CreatedAt
	if _, err := tx.ExecContext(ctx, `INSERT INTO holds (`+holdColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NULL, '{}', '{}')`,
		n.ID, n.TargetKind, n.TargetID, int64(n.Generation), n.State, holdJSON(n.Actor), holdJSON(n.Delegate), n.Reason, n.AttemptID,
		holdJSON(n.Runner), holdJSON(n.VM), n.Origin, n.CreatedAt, n.UpdatedAt); err != nil {
		return nil, false, fmt.Errorf("create hold: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("create hold: %w", err)
	}
	return &n, true, nil
}

// GetHold implements domain.HoldStore.
func (s *Store) GetHold(ctx context.Context, id string) (*domain.Hold, error) {
	return getHold(ctx, s.db, `id = $1`, id)
}

// ActiveHold implements domain.HoldStore.
func (s *Store) ActiveHold(ctx context.Context, kind, id string) (*domain.Hold, error) {
	return getHold(ctx, s.db, `target_kind = $1 AND target_id = $2 AND state <> 'released'`, kind, id)
}

// ReleaseHold implements domain.HoldStore.
func (s *Store) ReleaseHold(ctx context.Context, id string, generation uint32, by, delegate domain.HoldActor, at time.Time) (*domain.Hold, error) {
	at = domain.NormalizeTimestamp(at)
	res, err := s.db.ExecContext(ctx, `UPDATE holds SET state = 'released', released_at = $1, updated_at = $1,
		released_by = $2, released_delegate = $3
		WHERE id = $4 AND generation = $5 AND state <> 'released'`,
		at, holdJSON(by), holdJSON(delegate), id, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("release hold: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("release hold: %w", err)
	}
	h, err := s.GetHold(ctx, id)
	if err != nil {
		return nil, err
	}
	if n == 1 {
		return h, nil
	}
	if !h.Open() {
		return nil, &domain.HoldConflictError{Code: domain.HoldConflictAlreadyReleased, Hold: h}
	}
	return nil, &domain.HoldConflictError{Code: domain.HoldConflictStaleGeneration, Hold: h}
}

// UpdateHold implements domain.HoldStore. It compares the stored state and
// deliveries, so a concurrent update makes it read the hold again.
func (s *Store) UpdateHold(ctx context.Context, id string, generation uint32, fn func(*domain.Hold) (bool, error)) (*domain.Hold, error) {
	for range 8 {
		h, err := s.GetHold(ctx, id)
		if err != nil {
			return nil, err
		}
		if h.Generation != generation {
			return nil, &domain.HoldConflictError{Code: domain.HoldConflictStaleGeneration, Hold: h}
		}
		if !h.Open() {
			return nil, &domain.HoldConflictError{Code: domain.HoldConflictAlreadyReleased, Hold: h}
		}
		oldState, oldRunner, oldVM, oldAttempt := h.State, holdJSON(h.Runner), holdJSON(h.VM), h.AttemptID
		changed, err := fn(h)
		if err != nil || !changed {
			return h, err
		}
		h.UpdatedAt = domain.NormalizeTimestamp(h.UpdatedAt)
		res, err := s.db.ExecContext(ctx, `UPDATE holds SET state = $1, runner_delivery = $2, vm_delivery = $3,
			attempt_id = $4, updated_at = $5
			WHERE id = $6 AND generation = $7 AND state = $8 AND runner_delivery = $9 AND vm_delivery = $10 AND attempt_id = $11`,
			h.State, holdJSON(h.Runner), holdJSON(h.VM), h.AttemptID, h.UpdatedAt,
			id, int64(generation), oldState, oldRunner, oldVM, oldAttempt)
		if err != nil {
			return nil, fmt.Errorf("update hold: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, fmt.Errorf("update hold: %w", err)
		} else if n == 1 {
			return s.GetHold(ctx, id)
		}
	}
	return nil, fmt.Errorf("update hold: %w", domain.ErrInvalidState)
}

// PutHoldAttempt implements domain.HoldAttemptStore.
func (s *Store) PutHoldAttempt(ctx context.Context, a domain.HoldAttempt) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO hold_attempts (target_kind, target_id, spawn_attempt_id, vm_id, incarnation_id, await_stop, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (target_kind, target_id) DO UPDATE SET spawn_attempt_id = excluded.spawn_attempt_id,
			vm_id = excluded.vm_id, incarnation_id = excluded.incarnation_id, await_stop = excluded.await_stop,
			updated_at = excluded.updated_at`,
		a.TargetKind, a.TargetID, a.SpawnAttemptID, a.VMID, a.IncarnationID, a.AwaitStop, domain.NormalizeTimestamp(a.UpdatedAt))
	if err != nil {
		return fmt.Errorf("put hold attempt: %w", err)
	}
	return nil
}

func getHoldAttempt(ctx context.Context, db queryer, where string, args ...any) (*domain.HoldAttempt, error) {
	var a domain.HoldAttempt
	err := db.QueryRowContext(ctx, `SELECT target_kind, target_id, spawn_attempt_id, vm_id, incarnation_id, await_stop, updated_at
		FROM hold_attempts WHERE `+where, args...).Scan(&a.TargetKind, &a.TargetID, &a.SpawnAttemptID, &a.VMID, &a.IncarnationID, &a.AwaitStop, &a.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: hold attempt", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get hold attempt: %w", err)
	}
	a.UpdatedAt = a.UpdatedAt.UTC()
	return &a, nil
}

// GetHoldAttempt implements domain.HoldAttemptStore.
func (s *Store) GetHoldAttempt(ctx context.Context, kind, id string) (*domain.HoldAttempt, error) {
	return getHoldAttempt(ctx, s.db, `target_kind = $1 AND target_id = $2`, kind, id)
}

// HoldAttemptByVM implements domain.HoldAttemptStore.
func (s *Store) HoldAttemptByVM(ctx context.Context, vmID string) (*domain.HoldAttempt, error) {
	if vmID == "" {
		return nil, fmt.Errorf("%w: hold attempt", domain.ErrNotFound)
	}
	return getHoldAttempt(ctx, s.db, `vm_id = $1 ORDER BY updated_at DESC LIMIT 1`, vmID)
}

// ListHoldAttemptsAwaitingStop implements domain.HoldAttemptStore.
func (s *Store) ListHoldAttemptsAwaitingStop(ctx context.Context) ([]domain.HoldAttempt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT target_kind, target_id, spawn_attempt_id, vm_id, incarnation_id, await_stop, updated_at
		FROM hold_attempts WHERE await_stop ORDER BY target_kind, target_id`)
	if err != nil {
		return nil, fmt.Errorf("list hold attempts awaiting stop: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.HoldAttempt
	for rows.Next() {
		var a domain.HoldAttempt
		if err := rows.Scan(&a.TargetKind, &a.TargetID, &a.SpawnAttemptID, &a.VMID, &a.IncarnationID, &a.AwaitStop, &a.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan hold attempt: %w", err)
		}
		a.UpdatedAt = a.UpdatedAt.UTC()
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list hold attempts awaiting stop: %w", err)
	}
	return out, nil
}
