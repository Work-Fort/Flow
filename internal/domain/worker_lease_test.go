// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"testing"
	"time"
)

func TestWorkerLease_ActiveAt(t *testing.T) {
	now := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		change func(*WorkerLease)
		want   bool
	}{
		"open":           {func(*WorkerLease) {}, true},
		"ended":          {func(l *WorkerLease) { l.EndedAt = &now }, false},
		"stop requested": {func(l *WorkerLease) { l.StopRequested = true }, false},
		"at its end":     {func(l *WorkerLease) { l.ExpiresAt = now }, false},
		"no expiry":      {func(l *WorkerLease) { l.ExpiresAt = time.Time{} }, false},
		"generation 0":   {func(l *WorkerLease) { l.Generation = 0 }, false},
		"no agent":       {func(l *WorkerLease) { l.AgentID = "" }, false},
		"no node":        {func(l *WorkerLease) { l.NodeID = "" }, false},
		"no drive":       {func(l *WorkerLease) { l.SecretsDriveID = "" }, false},
	} {
		l := &WorkerLease{AttemptID: "spa_1", WorkItemID: "wi_1", AgentID: "app-dev", Generation: 1, NodeID: "node-1", SecretsDriveID: "drv", ExpiresAt: now.Add(time.Second)}
		c.change(l)
		if got := l.ActiveAt(now); got != c.want {
			t.Errorf("%s: active = %v, want %v", name, got, c.want)
		}
	}
	if (*WorkerLease)(nil).ActiveAt(now) {
		t.Error("no lease is active")
	}
}
