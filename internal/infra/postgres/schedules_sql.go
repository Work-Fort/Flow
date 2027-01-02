// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// q numbers the ? placeholders of query for Postgres ($1, $2, ...). The
// queries it is used on have no ? in string literals.
func q(query string) string {
	var b strings.Builder
	n := 0
	for _, r := range query {
		if r == '?' {
			n++
			b.WriteString("$" + strconv.Itoa(n))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// PurgeAgentWakes implements domain.ScheduleStore.
func (s *Store) PurgeAgentWakes(ctx context.Context, now, ackedBefore time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM agent_wakes WHERE expires_at <= ? OR (acked_at IS NOT NULL AND acked_at < ?)`),
		domain.NormalizeTimestamp(now), domain.NormalizeTimestamp(ackedBefore))
	if err != nil {
		return 0, fmt.Errorf("purge wakes: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// PurgeResourceShares implements domain.ScheduleStore.
func (s *Store) PurgeResourceShares(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, q(`DELETE FROM resource_shares WHERE updated_at < ?`), domain.NormalizeTimestamp(before))
	if err != nil {
		return 0, fmt.Errorf("purge resource shares: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
