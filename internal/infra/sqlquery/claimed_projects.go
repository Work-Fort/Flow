// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ClaimedProjects implements domain.AuditEventStore for both backends.
func ClaimedProjects(ctx context.Context, db *sql.DB) (map[string]string, error) {
	const claimed, released = string(domain.AuditEventAgentClaimed), string(domain.AuditEventAgentReleased)
	rows, err := db.QueryContext(ctx, `SELECT agent_id, event_type, project FROM (
			SELECT agent_id, event_type, project,
				ROW_NUMBER() OVER (PARTITION BY agent_id ORDER BY occurred_at DESC, id DESC) AS newest
			FROM audit_events WHERE event_type IN ('`+claimed+`', '`+released+`')
		) latest WHERE newest = 1`)
	if err != nil {
		return nil, fmt.Errorf("query claimed projects: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var agent, event, project string
		if err := rows.Scan(&agent, &event, &project); err != nil {
			return nil, fmt.Errorf("scan claimed project: %w", err)
		}
		if event == released {
			project = ""
		}
		out[agent] = project
	}
	return out, rows.Err()
}
