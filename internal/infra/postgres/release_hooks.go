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

// ClaimReleaseHookDelivery records a pending delivery unless one is recorded.
func (s *Store) ClaimReleaseHookDelivery(ctx context.Context, d *domain.ReleaseHookDelivery) (bool, error) {
	now := domain.NormalizeTimestamp(time.Now())
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO release_hook_deliveries (instance_id, event_id, tool, tag, status, attempts, error, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		ON CONFLICT (instance_id, event_id) DO NOTHING`,
		d.InstanceID, d.EventID, d.Tool, d.Tag, domain.ReleaseHookPending, 0, "", now, now)
	if err != nil {
		return false, fmt.Errorf("claim release hook delivery: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("claim release hook delivery: %w", err)
	}
	if n == 1 {
		d.Status, d.Attempts, d.Error, d.CreatedAt, d.UpdatedAt = domain.ReleaseHookPending, 0, "", now, now
	}
	return n == 1, nil
}

// FinishReleaseHookDelivery saves the outcome of a delivery.
func (s *Store) FinishReleaseHookDelivery(ctx context.Context, d *domain.ReleaseHookDelivery) error {
	now := domain.NormalizeTimestamp(time.Now())
	res, err := s.db.ExecContext(ctx, `UPDATE release_hook_deliveries SET status = $1, attempts = $2, error = $3, updated_at = $4 WHERE instance_id = $5 AND event_id = $6`,
		d.Status, d.Attempts, d.Error, now, d.InstanceID, d.EventID)
	if err != nil {
		return fmt.Errorf("finish release hook delivery: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("%w: release hook delivery %s/%s", domain.ErrNotFound, d.InstanceID, d.EventID)
	}
	d.UpdatedAt = now
	return nil
}

// GetReleaseHookDelivery returns the delivery of one event to one instance.
func (s *Store) GetReleaseHookDelivery(ctx context.Context, instanceID, eventID string) (*domain.ReleaseHookDelivery, error) {
	d := domain.ReleaseHookDelivery{InstanceID: instanceID, EventID: eventID}
	err := s.db.QueryRowContext(ctx,
		`SELECT tool, tag, status, attempts, error, created_at, updated_at FROM release_hook_deliveries WHERE instance_id = $1 AND event_id = $2`,
		instanceID, eventID).Scan(&d.Tool, &d.Tag, &d.Status, &d.Attempts, &d.Error, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: release hook delivery %s/%s", domain.ErrNotFound, instanceID, eventID)
	}
	if err != nil {
		return nil, fmt.Errorf("get release hook delivery: %w", err)
	}
	d.CreatedAt, d.UpdatedAt = d.CreatedAt.UTC(), d.UpdatedAt.UTC()
	return &d, nil
}
