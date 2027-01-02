// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// q returns query as is: SQLite takes ? placeholders.
func q(query string) string { return query }

// PurgeAgentWakes implements domain.ScheduleStore.
func (s *Store) PurgeAgentWakes(ctx context.Context, now, ackedBefore time.Time) (int64, error) {
	n, err := s.deleteInBatches(ctx, "agent_wakes", purgeableWakes, domain.NormalizeTimestamp(now), domain.NormalizeTimestamp(ackedBefore))
	if err != nil {
		return n, fmt.Errorf("purge wakes: %w", err)
	}
	return n, nil
}

// purgeableWakes selects expired wakes and old acknowledged ones; both sides have
// an index.
const purgeableWakes = `expires_at <= ? OR (acked_at IS NOT NULL AND acked_at < ?)`

// PurgeResourceShares implements domain.ScheduleStore.
func (s *Store) PurgeResourceShares(ctx context.Context, before time.Time) (int64, error) {
	n, err := s.deleteInBatches(ctx, "resource_shares", `updated_at < ?`, domain.NormalizeTimestamp(before))
	if err != nil {
		return n, fmt.Errorf("purge resource shares: %w", err)
	}
	return n, nil
}
