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

func (s *Store) SetPRMerger(ctx context.Context, m *domain.PRMerger) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pr_mergers (work_item_id, pr_number, head_sha, kind, principal, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (work_item_id) DO UPDATE SET pr_number = excluded.pr_number, head_sha = excluded.head_sha,
			kind = excluded.kind, principal = excluded.principal, recorded_at = excluded.recorded_at`,
		m.WorkItemID, m.Number, m.Head, m.Kind, m.Principal, domain.NormalizeTimestamp(time.Now()))
	if err != nil {
		return fmt.Errorf("set pr_merger: %w", err)
	}
	return nil
}

func (s *Store) GetPRMerger(ctx context.Context, workItemID string) (*domain.PRMerger, error) {
	m := domain.PRMerger{WorkItemID: workItemID}
	err := s.db.QueryRowContext(ctx,
		`SELECT pr_number, head_sha, kind, principal FROM pr_mergers WHERE work_item_id = $1`, workItemID,
	).Scan(&m.Number, &m.Head, &m.Kind, &m.Principal)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: pr merger of work_item %q", domain.ErrNotFound, workItemID)
	}
	if err != nil {
		return nil, fmt.Errorf("get pr_merger: %w", err)
	}
	return &m, nil
}

func (s *Store) DeletePRMerger(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM pr_mergers WHERE work_item_id = $1`, workItemID); err != nil {
		return fmt.Errorf("delete pr_merger: %w", err)
	}
	return nil
}
