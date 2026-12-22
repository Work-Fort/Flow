// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// MarkExternalEdit implements domain.ExternalEditStore.
func (s *Store) MarkExternalEdit(ctx context.Context, workItemID string) error {
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO external_item_edits (work_item_id, marked_at) VALUES ($1, $2)
		ON CONFLICT (work_item_id) DO NOTHING`,
		workItemID, domain.NormalizeTimestamp(time.Now())); err != nil {
		return fmt.Errorf("mark external edit: %w", err)
	}
	return nil
}

// ExternallyEdited implements domain.ExternalEditStore.
func (s *Store) ExternallyEdited(ctx context.Context, workItemIDs ...string) (bool, error) {
	for _, id := range workItemIDs {
		var n int
		if err := s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM external_item_edits WHERE work_item_id = $1`, id).Scan(&n); err != nil {
			return false, fmt.Errorf("get external edit: %w", err)
		}
		if n > 0 {
			return true, nil
		}
	}
	return false, nil
}
