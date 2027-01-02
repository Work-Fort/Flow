// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// GetUserPreferences returns a user's preferences, empty when they set none.
func (s *Store) GetUserPreferences(ctx context.Context, principal string) (*domain.UserPreferences, error) {
	var within sql.NullInt64
	p := &domain.UserPreferences{}
	m := &p.NoticeMentions
	err := s.db.QueryRowContext(ctx, `
		SELECT badge_due_within, mention_comments, mention_reviews, mention_status, mention_gate_cards,
			quick_view_discussion_hidden
		FROM user_preferences WHERE principal = $1`, domain.PreferencePrincipal(principal)).
		Scan(&within, &m.Comments, &m.Reviews, &m.Status, &m.GateCards, &p.QuickViewDiscussionHidden)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("get user preferences: %w", err)
	}
	if within.Valid {
		d := time.Duration(within.Int64)
		p.BadgeDueWithin = &d
	}
	if err := s.loadWorkspacePreferences(ctx, principal, p); err != nil {
		return nil, fmt.Errorf("get workspace preferences: %w", err)
	}
	return p, nil
}

func (s *Store) loadWorkspacePreferences(ctx context.Context, principal string, p *domain.UserPreferences) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT instance_id, view, scope FROM user_workspace_preferences WHERE principal = $1`,
		domain.PreferencePrincipal(principal))
	if err != nil {
		return err
	}
	defer rows.Close()
	p.WorkspaceViews, p.WorkspaceScopes = map[string]string{}, map[string]string{}
	for rows.Next() {
		var id string
		var view, scope sql.NullString
		if err := rows.Scan(&id, &view, &scope); err != nil {
			return err
		}
		if view.Valid {
			p.WorkspaceViews[id] = view.String
		}
		if scope.Valid {
			p.WorkspaceScopes[id] = scope.String
		}
	}
	return rows.Err()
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

// SetQuickViewDiscussionHidden stores whether the quick view hides the discussion.
func (s *Store) SetQuickViewDiscussionHidden(ctx context.Context, principal string, hidden bool) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO user_preferences (principal, quick_view_discussion_hidden, updated_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (principal) DO UPDATE SET
			quick_view_discussion_hidden = excluded.quick_view_discussion_hidden, updated_at = excluded.updated_at`,
		domain.PreferencePrincipal(principal), hidden, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("set quick view discussion: %w", err)
	}
	return nil
}

// SetWorkspacePreferences merges views and scopes by instance ID; an empty
// value removes the entry.
func (s *Store) SetWorkspacePreferences(ctx context.Context, principal string, views, scopes map[string]string) error {
	who := domain.PreferencePrincipal(principal)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("set workspace preferences: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range []struct {
		entries map[string]string
		upsert  string
	}{
		{views, `
			INSERT INTO user_workspace_preferences (principal, instance_id, view) VALUES ($1, $2, $3)
			ON CONFLICT (principal, instance_id) DO UPDATE SET view = excluded.view`},
		{scopes, `
			INSERT INTO user_workspace_preferences (principal, instance_id, scope) VALUES ($1, $2, $3)
			ON CONFLICT (principal, instance_id) DO UPDATE SET scope = excluded.scope`},
	} {
		// In one order, so concurrent saves don't deadlock.
		for _, id := range slices.Sorted(maps.Keys(c.entries)) {
			value := sql.NullString{String: c.entries[id], Valid: c.entries[id] != ""}
			if _, err := tx.ExecContext(ctx, c.upsert, who, id, value); err != nil {
				return fmt.Errorf("set workspace preferences: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM user_workspace_preferences WHERE principal = $1 AND view IS NULL AND scope IS NULL`, who); err != nil {
		return fmt.Errorf("set workspace preferences: %w", err)
	}
	var nViews, nScopes int
	if err := tx.QueryRowContext(ctx, `
		SELECT COUNT(view), COUNT(scope) FROM user_workspace_preferences WHERE principal = $1`, who).
		Scan(&nViews, &nScopes); err != nil {
		return fmt.Errorf("set workspace preferences: %w", err)
	}
	if max(nViews, nScopes) > domain.MaxWorkspacePreferences {
		return fmt.Errorf("%w: workspace_views and workspace_scopes hold at most %d entries each", domain.ErrValidation, domain.MaxWorkspacePreferences)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("set workspace preferences: %w", err)
	}
	return nil
}
