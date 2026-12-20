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

func (s *Store) SetPRRework(ctx context.Context, r *domain.PRRework) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pr_reworks (work_item_id, head_sha, reason, recorded_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (work_item_id) DO UPDATE SET
			head_sha = excluded.head_sha, reason = excluded.reason, recorded_at = excluded.recorded_at`,
		r.WorkItemID, r.Head, r.Reason, domain.NormalizeTimestamp(time.Now()))
	if err != nil {
		return fmt.Errorf("set pr_rework: %w", err)
	}
	return nil
}

func (s *Store) GetPRRework(ctx context.Context, workItemID string) (*domain.PRRework, error) {
	r := domain.PRRework{WorkItemID: workItemID}
	err := s.db.QueryRowContext(ctx,
		`SELECT head_sha, reason FROM pr_reworks WHERE work_item_id = $1`, workItemID,
	).Scan(&r.Head, &r.Reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: pr rework of work_item %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get pr_rework: %w", err)
	}
	return &r, nil
}

func (s *Store) DeletePRRework(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pr_reworks WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete pr_rework: %w", err)
	}
	return nil
}
