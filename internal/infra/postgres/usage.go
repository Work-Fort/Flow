// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

// CountUsage implements domain.UsageStore.
func (s *Store) CountUsage(ctx context.Context, start, end time.Time) (domain.UsageCounts, error) {
	return sqlquery.CountUsage(ctx, s.db, q, start, end)
}
