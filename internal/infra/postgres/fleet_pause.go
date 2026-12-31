// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// GetFleetPause implements domain.FleetPauseStore.
func (s *Store) GetFleetPause(ctx context.Context) (*domain.FleetPause, error) {
	var state string
	err := s.db.QueryRowContext(ctx, `SELECT state FROM fleet_pause WHERE id = 1`).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: fleet pause", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get fleet pause: %w", err)
	}
	var p domain.FleetPause
	if err := json.Unmarshal([]byte(state), &p); err != nil {
		return nil, fmt.Errorf("decode fleet pause: %w", err)
	}
	return &p, nil
}

// PutFleetPause implements domain.FleetPauseStore.
func (s *Store) PutFleetPause(ctx context.Context, p domain.FleetPause) error {
	state, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode fleet pause: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO fleet_pause (id, state) VALUES (1, $1)
		ON CONFLICT (id) DO UPDATE SET state = excluded.state`, string(state)); err != nil {
		return fmt.Errorf("put fleet pause: %w", err)
	}
	return nil
}

const pauseHoldColumns = `work_item_id, vm_id, vm_generation, nexus_hold_id, vm_paused, created_at`

func scanPauseHold(row interface{ Scan(...any) error }) (*domain.WorkerPauseHold, error) {
	var h domain.WorkerPauseHold
	var gen sql.NullInt64
	if err := row.Scan(&h.WorkItemID, &h.VMID, &gen, &h.NexusHoldID, &h.VMPaused, &h.CreatedAt); err != nil {
		return nil, err
	}
	if gen.Valid {
		g := uint32(gen.Int64)
		h.VMGeneration = &g
	}
	h.CreatedAt = h.CreatedAt.UTC()
	return &h, nil
}

// GetWorkerPauseHold implements domain.FleetPauseStore.
func (s *Store) GetWorkerPauseHold(ctx context.Context, workItemID string) (*domain.WorkerPauseHold, error) {
	h, err := scanPauseHold(s.db.QueryRowContext(ctx, `SELECT `+pauseHoldColumns+` FROM worker_pause_holds WHERE work_item_id = $1`, workItemID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: worker pause hold", domain.ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get worker pause hold: %w", err)
	}
	return h, nil
}

// ListWorkerPauseHolds implements domain.FleetPauseStore.
func (s *Store) ListWorkerPauseHolds(ctx context.Context) ([]domain.WorkerPauseHold, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+pauseHoldColumns+` FROM worker_pause_holds ORDER BY work_item_id`)
	if err != nil {
		return nil, fmt.Errorf("list worker pause holds: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []domain.WorkerPauseHold
	for rows.Next() {
		h, err := scanPauseHold(rows)
		if err != nil {
			return nil, fmt.Errorf("scan worker pause hold: %w", err)
		}
		out = append(out, *h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list worker pause holds: %w", err)
	}
	return out, nil
}

// PutWorkerPauseHold implements domain.FleetPauseStore.
func (s *Store) PutWorkerPauseHold(ctx context.Context, h domain.WorkerPauseHold) error {
	var gen sql.NullInt64
	if h.VMGeneration != nil {
		gen = sql.NullInt64{Int64: int64(*h.VMGeneration), Valid: true}
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO worker_pause_holds (`+pauseHoldColumns+`) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (work_item_id) DO UPDATE SET vm_id = excluded.vm_id, vm_generation = excluded.vm_generation,
			nexus_hold_id = excluded.nexus_hold_id, vm_paused = excluded.vm_paused, created_at = excluded.created_at`,
		h.WorkItemID, h.VMID, gen, h.NexusHoldID, h.VMPaused, domain.NormalizeTimestamp(h.CreatedAt)); err != nil {
		return fmt.Errorf("put worker pause hold: %w", err)
	}
	return nil
}

// DeleteWorkerPauseHold implements domain.FleetPauseStore.
func (s *Store) DeleteWorkerPauseHold(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM worker_pause_holds WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete worker pause hold: %w", err)
	}
	return nil
}
