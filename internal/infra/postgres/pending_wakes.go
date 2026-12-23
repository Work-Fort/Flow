// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

const pendingWakeCols = "agent_id, id, reason, channel, seq, message_id, requested_by, status, last_error, failures, first_seen, requested_at, hold_since, next_retry_at, announced, hold_ended"

// PutPendingWake inserts or replaces the pending wake of w.AgentID.
func (s *Store) PutPendingWake(ctx context.Context, w *domain.PendingWake) error {
	hold := sql.NullTime{Time: w.HoldSince.UTC(), Valid: !w.HoldSince.IsZero()}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pending_agent_wakes (`+pendingWakeCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT (agent_id) DO UPDATE SET
			id = excluded.id, reason = excluded.reason, channel = excluded.channel,
			seq = excluded.seq, message_id = excluded.message_id,
			requested_by = excluded.requested_by, status = excluded.status,
			last_error = excluded.last_error, failures = excluded.failures,
			first_seen = excluded.first_seen, requested_at = excluded.requested_at,
			hold_since = excluded.hold_since, next_retry_at = excluded.next_retry_at,
			announced = excluded.announced, hold_ended = excluded.hold_ended`,
		w.AgentID, w.ID, w.Reason, w.Channel, w.Seq, w.MessageID, w.RequestedBy, string(w.Status), w.LastError, w.Failures,
		w.FirstSeen.UTC(), w.RequestedAt.UTC(), hold, w.NextRetryAt.UTC(), w.Announced, w.HoldEnded)
	if err != nil {
		return fmt.Errorf("put pending wake: %w", err)
	}
	return nil
}

func scanPendingWake(row interface{ Scan(...any) error }) (*domain.PendingWake, error) {
	var w domain.PendingWake
	var hold sql.NullTime
	err := row.Scan(&w.AgentID, &w.ID, &w.Reason, &w.Channel, &w.Seq, &w.MessageID, &w.RequestedBy, &w.Status, &w.LastError, &w.Failures,
		&w.FirstSeen, &w.RequestedAt, &hold, &w.NextRetryAt, &w.Announced, &w.HoldEnded)
	if err != nil {
		return nil, err
	}
	if hold.Valid {
		w.HoldSince = hold.Time
	}
	return &w, nil
}

// GetPendingWake returns the pending wake of an agent.
func (s *Store) GetPendingWake(ctx context.Context, agentID string) (*domain.PendingWake, error) {
	w, err := scanPendingWake(s.db.QueryRowContext(ctx,
		`SELECT `+pendingWakeCols+` FROM pending_agent_wakes WHERE agent_id = $1`, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: pending wake of %q", domain.ErrNotFound, agentID)
	}
	if err != nil {
		return nil, fmt.Errorf("get pending wake: %w", err)
	}
	return w, nil
}

// ListPendingWakes returns every pending wake, oldest first.
func (s *Store) ListPendingWakes(ctx context.Context) ([]*domain.PendingWake, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+pendingWakeCols+` FROM pending_agent_wakes ORDER BY first_seen, agent_id`)
	if err != nil {
		return nil, fmt.Errorf("list pending wakes: %w", err)
	}
	defer rows.Close()
	var out []*domain.PendingWake
	for rows.Next() {
		w, err := scanPendingWake(rows)
		if err != nil {
			return nil, fmt.Errorf("scan pending wake: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// DeletePendingWake removes an agent's pending wake, if any.
func (s *Store) DeletePendingWake(ctx context.Context, agentID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pending_agent_wakes WHERE agent_id = $1`, agentID); err != nil {
		return fmt.Errorf("delete pending wake: %w", err)
	}
	return nil
}
