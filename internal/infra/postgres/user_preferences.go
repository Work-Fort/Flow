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

// GetUserPreferences returns a user's preferences, empty when they set none.
func (s *Store) GetUserPreferences(ctx context.Context, principal string) (*domain.UserPreferences, error) {
	var within sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		`SELECT badge_due_within FROM user_preferences WHERE principal = $1`, domain.PreferencePrincipal(principal)).Scan(&within)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("get user preferences: %w", err)
	}
	p := &domain.UserPreferences{}
	if within.Valid {
		d := time.Duration(within.Int64)
		p.BadgeDueWithin = &d
	}
	return p, nil
}

// SetBadgeDueWithin stores a user's badge window; nil removes it.
func (s *Store) SetBadgeDueWithin(ctx context.Context, principal string, d *time.Duration) error {
	var within sql.NullInt64
	if d != nil {
		within = sql.NullInt64{Int64: int64(*d), Valid: true}
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_preferences (principal, badge_due_within, updated_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (principal) DO UPDATE SET
			badge_due_within = excluded.badge_due_within, updated_at = excluded.updated_at`,
		domain.PreferencePrincipal(principal), within, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("set badge window: %w", err)
	}
	return nil
}
