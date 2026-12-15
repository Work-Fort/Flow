// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// GetGitHubEventCursor returns how far an instance has read a repo's feed.
func (s *Store) GetGitHubEventCursor(ctx context.Context, instanceID, repo string) (*domain.GitHubEventCursor, error) {
	c := domain.GitHubEventCursor{InstanceID: instanceID, Repo: repo}
	var baseline sql.NullTime
	err := s.db.QueryRowContext(ctx,
		`SELECT feed_id, after_seq, primed, baseline_at FROM github_event_cursors WHERE instance_id = $1 AND repo = $2`,
		instanceID, repo).Scan(&c.FeedID, &c.After, &c.Primed, &baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: github event cursor %s/%s", domain.ErrNotFound, instanceID, repo)
	}
	if err != nil {
		return nil, fmt.Errorf("get github event cursor: %w", err)
	}
	if baseline.Valid {
		c.BaselineAt = baseline.Time.UTC()
	}
	return &c, nil
}

// PutGitHubEventCursor inserts or replaces a cursor.
func (s *Store) PutGitHubEventCursor(ctx context.Context, c *domain.GitHubEventCursor) error {
	baseline := sql.NullTime{Time: domain.NormalizeTimestamp(c.BaselineAt), Valid: !c.BaselineAt.IsZero()}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO github_event_cursors (instance_id, repo, feed_id, after_seq, primed, baseline_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (instance_id, repo) DO UPDATE SET
			feed_id = excluded.feed_id, after_seq = excluded.after_seq, primed = excluded.primed, baseline_at = excluded.baseline_at`,
		c.InstanceID, c.Repo, c.FeedID, c.After, c.Primed, baseline)
	if err != nil {
		return fmt.Errorf("put github event cursor: %w", err)
	}
	return nil
}
