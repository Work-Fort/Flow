// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

// ListStoredAttachments implements domain.StorageUsageStore.
func (s *Store) ListStoredAttachments(ctx context.Context) ([]domain.StoredAttachment, error) {
	return sqlquery.ListStoredAttachments(ctx, s.db)
}
