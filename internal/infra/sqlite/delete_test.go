// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// Purging wakes runs every minute and must not read the whole table.
func TestPurgeAgentWakesUsesIndexes(t *testing.T) {
	s := openTest(t, "")
	rows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT rowid FROM agent_wakes WHERE `+purgeableWakes+` LIMIT 1`, time.Now(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	got := strings.Join(plan, "; ")
	if strings.Contains(got, "SCAN") || !strings.Contains(got, "idx_agent_wakes_expires") || !strings.Contains(got, "idx_agent_wakes_acked") {
		t.Errorf("plan = %s", got)
	}
}

func TestDeleteInBatches(t *testing.T) {
	s := openTest(t, "")
	const old = 2*deleteBatch + 1
	if _, err := s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO audit_events (id, event_type, agent_id, workflow_id, project)
		SELECT 'ae_' || i, 'lease_renewed', 'a', 'w', CASE WHEN i <= ? THEN 'old' ELSE 'kept' END FROM n`, old+3, old); err != nil {
		t.Fatal(err)
	}
	left := func() (n int) {
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.deleteInBatches(ctx, "audit_events", `project = ?`, "old"); !errors.Is(err, context.Canceled) {
		t.Errorf("with an ended context: %v", err)
	}
	if n := left(); n != old+3 {
		t.Fatalf("%d rows left, want %d", n, old+3)
	}
	if n, err := s.deleteInBatches(t.Context(), "audit_events", `project = ?`, "old"); err != nil || n != old {
		t.Errorf("deleted %d, %v; want %d", n, err, old)
	}
	if n := left(); n != 3 {
		t.Errorf("%d rows left, want the 3 others", n)
	}
}
