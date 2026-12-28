// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// usageSQL is one statement, so that all counts are of the same moment. Audit
// events are left out on purpose: they are pruned. UNION removes duplicates.
const usageSQL = `SELECT
	(SELECT COUNT(*) FROM work_items WHERE created_at >= ? AND created_at < ?),
	(SELECT COUNT(*) FROM (
		SELECT work_item_id FROM transition_history WHERE timestamp >= ? AND timestamp < ?
		UNION SELECT work_item_id FROM approvals WHERE timestamp >= ? AND timestamp < ?
		UNION SELECT work_item_id FROM work_item_comments
			WHERE created_at >= ? AND created_at < ? AND kind IN ('` + domain.CommentKindComment + `', '` + domain.CommentKindReview + `')
	) worked_on),
	(SELECT COUNT(*) FROM transition_history WHERE timestamp >= ? AND timestamp < ?)`

// CountUsage implements domain.UsageStore for both backends. q translates the
// placeholders.
func CountUsage(ctx context.Context, db *sql.DB, q func(string) string, start, end time.Time) (domain.UsageCounts, error) {
	// SQLite compares the text of times, which is only in order in UTC.
	start, end = start.UTC(), end.UTC()
	var c domain.UsageCounts
	err := db.QueryRowContext(ctx, q(usageSQL), start, end, start, end, start, end, start, end, start, end).
		Scan(&c.ItemsCreated, &c.ItemsWorkedOn, &c.StepChanges)
	if err != nil {
		return domain.UsageCounts{}, fmt.Errorf("count usage: %w", err)
	}
	return c, nil
}
