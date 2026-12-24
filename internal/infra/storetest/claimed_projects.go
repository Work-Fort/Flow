// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunClaimedProjects runs the ClaimedProjects contract tests against the store
// returned by open (a fresh, empty store per call).
func RunClaimedProjects(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, e := range []domain.AuditEvent{
		{Type: domain.AuditEventAgentClaimed, AgentID: "moved", Project: "alpha"},
		{Type: domain.AuditEventAgentClaimed, AgentID: "gone", Project: "alpha"},
		{Type: domain.AuditEventAgentReleased, AgentID: "moved", Project: "alpha"},
		{Type: domain.AuditEventAgentClaimed, AgentID: "moved", Project: "beta"},
		{Type: domain.AuditEventLeaseRenewed, AgentID: "moved", Project: "gamma"},
		{Type: domain.AuditEventAgentReleased, AgentID: "gone", Project: "alpha"},
		{Type: domain.AuditEventLeaseRenewed, AgentID: "never", Project: "alpha"},
	} {
		at = at.Add(time.Second)
		e.OccurredAt = at
		if err := s.RecordAuditEvent(ctx, &e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ClaimedProjects(ctx)
	if want := map[string]string{"moved": "beta", "gone": ""}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("ClaimedProjects = %v, %v; want %v", got, err, want)
	}
}
