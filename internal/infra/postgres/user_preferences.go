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
	p := &domain.UserPreferences{}
	m := &p.NoticeMentions
	err := s.db.QueryRowContext(ctx, `
		SELECT badge_due_within, mention_comments, mention_reviews, mention_status, mention_gate_cards
		FROM user_preferences WHERE principal = $1`, domain.PreferencePrincipal(principal)).
		Scan(&within, &m.Comments, &m.Reviews, &m.Status, &m.GateCards)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("get user preferences: %w", err)
	}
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

// SetNoticeMentions stores the choices set in m and keeps the others.
func (s *Store) SetNoticeMentions(ctx context.Context, principal string, m domain.NoticeMentions) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_preferences (principal, mention_comments, mention_reviews, mention_status, mention_gate_cards, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (principal) DO UPDATE SET
			mention_comments = COALESCE(excluded.mention_comments, user_preferences.mention_comments),
			mention_reviews = COALESCE(excluded.mention_reviews, user_preferences.mention_reviews),
			mention_status = COALESCE(excluded.mention_status, user_preferences.mention_status),
			mention_gate_cards = COALESCE(excluded.mention_gate_cards, user_preferences.mention_gate_cards),
			updated_at = excluded.updated_at`,
		domain.PreferencePrincipal(principal), m.Comments, m.Reviews, m.Status, m.GateCards, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("set notice mentions: %w", err)
	}
	return nil
}

// ClearNoticeMentions removes every choice of the user.
func (s *Store) ClearNoticeMentions(ctx context.Context, principal string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE user_preferences SET mention_comments = NULL, mention_reviews = NULL,
			mention_status = NULL, mention_gate_cards = NULL, updated_at = $1
		WHERE principal = $2`, time.Now().UTC(), domain.PreferencePrincipal(principal))
	if err != nil {
		return fmt.Errorf("clear notice mentions: %w", err)
	}
	return nil
}
