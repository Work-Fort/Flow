// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"database/sql"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunningWorkersSQL builds the query of CountRunningWorkers. itemID is the
// backend's expression for the work item ID in an audit event's payload.
func RunningWorkersSQL(itemID string) string {
	types := make([]string, len(domain.WorkerLifecycleEvents))
	for i, t := range domain.WorkerLifecycleEvents {
		types[i] = "'" + string(t) + "'" // constants
	}
	return `SELECT workflow_id, COUNT(*) FROM (
			SELECT workflow_id, event_type,
				ROW_NUMBER() OVER (PARTITION BY workflow_id, ` + itemID + ` ORDER BY occurred_at DESC, id DESC) AS newest
			FROM audit_events WHERE event_type IN (` + strings.Join(types, ", ") + `) AND ` + itemID + ` IS NOT NULL
		) latest WHERE newest = 1 AND event_type = '` + string(domain.AuditEventWorkerSpawned) + `' GROUP BY workflow_id`
}

// ScanCounts reads rows of a name and a count, and closes them.
func ScanCounts(rows *sql.Rows) (map[string]int, error) {
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var name string
		var n int
		if err := rows.Scan(&name, &n); err != nil {
			return nil, fmt.Errorf("scan count: %w", err)
		}
		out[name] = n
	}
	return out, rows.Err()
}
