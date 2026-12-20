// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"maps"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunRunningWorkers runs the CountRunningWorkers contract tests against the
// store returned by open (a fresh, empty store per call).
func RunRunningWorkers(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if got, err := s.CountRunningWorkers(ctx); err != nil || len(got) != 0 {
		t.Fatalf("empty store: %v, %v", got, err)
	}
	at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	record := func(instance, payload string, types ...domain.AuditEventType) {
		t.Helper()
		for _, typ := range types {
			at = at.Add(time.Second)
			if err := s.RecordAuditEvent(ctx, &domain.AuditEvent{
				Type: typ, WorkflowID: instance, OccurredAt: at, Payload: json.RawMessage(payload),
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	item := func(id string) string { return `{"work_item_id":"` + id + `"}` }
	const (
		queued, spawned = domain.AuditEventWorkerSpawnQueued, domain.AuditEventWorkerSpawned
		exited, down    = domain.AuditEventWorkerExited, domain.AuditEventWorkerTornDown
	)
	record("ins_a", item("wi_1"), queued, spawned)
	record("ins_a", item("wi_2"), spawned, exited, down, spawned)                 // started again
	record("ins_a", item("wi_3"), spawned, exited)                                // died
	record("ins_a", item("wi_4"), spawned, domain.AuditEventWorkerTeardownFailed) // still there
	record("ins_b", item("wi_5"), spawned, down)
	record("ins_c", item("wi_6"), spawned, domain.AuditEventWorkerStopped)
	record("ins_c", item("wi_7"), spawned)
	record("ins_d", `{}`, spawned) // names no item

	got, err := s.CountRunningWorkers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]int{"ins_a": 3, "ins_c": 1}; !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
