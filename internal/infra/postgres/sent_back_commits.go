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

func (s *Store) SetSentBackCommit(ctx context.Context, c *domain.SentBackCommit) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sent_back_commits (work_item_id, repo, branch, commit_sha, recorded_at)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (work_item_id) DO UPDATE SET
			repo = excluded.repo, branch = excluded.branch,
			commit_sha = excluded.commit_sha, recorded_at = excluded.recorded_at`,
		c.WorkItemID, c.Repo, c.Branch, c.Commit, domain.NormalizeTimestamp(time.Now()))
	if err != nil {
		return fmt.Errorf("set sent_back_commit: %w", err)
	}
	return nil
}

func (s *Store) GetSentBackCommit(ctx context.Context, workItemID string) (*domain.SentBackCommit, error) {
	c := domain.SentBackCommit{WorkItemID: workItemID}
	err := s.db.QueryRowContext(ctx,
		`SELECT repo, branch, commit_sha FROM sent_back_commits WHERE work_item_id = $1`, workItemID,
	).Scan(&c.Repo, &c.Branch, &c.Commit)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: sent-back commit of work_item %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get sent_back_commit: %w", err)
	}
	return &c, nil
}

func (s *Store) DeleteSentBackCommit(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sent_back_commits WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete sent_back_commit: %w", err)
	}
	return nil
}
