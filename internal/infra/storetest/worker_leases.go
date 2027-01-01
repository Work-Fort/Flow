// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkerLeases runs the WorkerLeaseStore contract tests.
func RunWorkerLeases(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), t.Context()
	seedWorkerRuns(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	lease := func(attempt, item string) *domain.WorkerLease {
		return &domain.WorkerLease{AttemptID: attempt, WorkItemID: item, AgentID: "app-dev", NodeID: "node-1", SecretsDriveID: "drv_" + attempt,
			GrantedAt: now, ExpiresAt: now.Add(time.Hour)}
	}
	grant := func(l *domain.WorkerLease, generation uint64) {
		t.Helper()
		if err := s.GrantWorkerLease(ctx, l); err != nil || l.Generation != generation {
			t.Fatalf("grant %s: generation %d, %v; want %d", l.AttemptID, l.Generation, err, generation)
		}
	}
	check := func(attempt string, active bool) *domain.WorkerLease {
		t.Helper()
		l, err := s.GetWorkerLease(ctx, attempt)
		if err != nil {
			t.Fatal(err)
		}
		if l.ActiveAt(now) != active {
			t.Errorf("lease %+v: active = %v, want %v", l, !active, active)
		}
		return l
	}

	if _, err := s.GetWorkerLease(ctx, "spa_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown attempt: %v", err)
	}
	// Two workers of the same agent at the same time.
	grant(lease("spa_1", "wi_1"), 1)
	grant(lease("spa_other", "wi_2"), 1)
	if got, want := *check("spa_1", true), *lease("spa_1", "wi_1"); got.AgentID != want.AgentID || got.NodeID != want.NodeID || got.SecretsDriveID != want.SecretsDriveID ||
		got.WorkItemID != want.WorkItemID || got.Generation != 1 || !got.GrantedAt.Equal(want.GrantedAt) || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("lease = %+v, want %+v", got, want)
	}
	if err := s.EndWorkerLeases(ctx, "wi_1", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := s.EndWorkerLeases(ctx, "wi_1", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if l := check("spa_1", false); l.EndedAt == nil || !l.EndedAt.Equal(now.Add(time.Second)) {
		t.Errorf("ended at %v, want the first end", l.EndedAt)
	}
	check("spa_other", true)

	// A renewal moves the end of an open lease that is soon over, and nothing else.
	renew := func(item string, want bool) {
		t.Helper()
		if done, err := s.RenewWorkerLease(ctx, item, now.Add(12*time.Hour), now.Add(24*time.Hour)); err != nil || done != want {
			t.Errorf("renew %s = %v, %v; want %v", item, done, err, want)
		}
	}
	renew("wi_2", true)
	if l := check("spa_other", true); !l.ExpiresAt.Equal(now.Add(24*time.Hour)) || l.Generation != 1 || !l.GrantedAt.Equal(now) {
		t.Errorf("renewed lease = %+v", l)
	}
	renew("wi_2", false) // not due
	renew("wi_1", false) // ended
	if l := check("spa_1", false); !l.ExpiresAt.Equal(now.Add(time.Hour)) {
		t.Errorf("ended lease = %+v", l)
	}

	// The start moved to another node.
	again := lease("spa_1", "wi_1")
	again.NodeID, again.SecretsDriveID = "node-2", "drv_2"
	grant(again, 2)
	if l := check("spa_1", true); l.NodeID != "node-2" || l.SecretsDriveID != "drv_2" || l.Generation != 2 {
		t.Errorf("lease = %+v, want generation 2 on node-2", l)
	}
	// Another attempt of the item replaces it.
	grant(lease("spa_2", "wi_1"), 1)
	check("spa_1", false)
	check("spa_2", true)
	check("spa_other", true)

	// A stored teardown counts at once, also for a lease granted after it.
	rec := &domain.WorkerTeardown{WorkItemID: "wi_1", InstanceID: "ins", Token: "t", NextRetryAt: now}
	if err := s.PutWorkerTeardown(ctx, rec); err != nil {
		t.Fatal(err)
	}
	if l := check("spa_2", false); l.EndedAt != nil || !l.StopRequested {
		t.Errorf("lease = %+v, want an open one with a requested stop", l)
	}
	grant(lease("spa_3", "wi_1"), 1)
	check("spa_3", false)
	check("spa_other", true)

	for name, change := range map[string]func(*domain.WorkerLease){
		"attempt": func(l *domain.WorkerLease) { l.AttemptID = "" },
		"agent":   func(l *domain.WorkerLease) { l.AgentID = "" },
		"node":    func(l *domain.WorkerLease) { l.NodeID = "" },
		"drive":   func(l *domain.WorkerLease) { l.SecretsDriveID = "" },
		"end":     func(l *domain.WorkerLease) { l.ExpiresAt = time.Time{} },
	} {
		l := lease("spa_bad", "wi_2")
		change(l)
		if err := s.GrantWorkerLease(ctx, l); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("lease without %s: %v", name, err)
		}
	}
	// An attempt stays with its item, and the refused grant ends nothing.
	if err := s.GrantWorkerLease(ctx, lease("spa_2", "wi_2")); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("attempt of another item: %v", err)
	}
	check("spa_other", true)

	// Every grant of one attempt has its own generation.
	var wg sync.WaitGroup
	var mu sync.Mutex
	seen := map[uint64]bool{}
	for range 8 {
		wg.Go(func() {
			l := lease("spa_other", "wi_2")
			err := s.GrantWorkerLease(ctx, l)
			mu.Lock()
			defer mu.Unlock()
			if err != nil || seen[l.Generation] {
				t.Errorf("generation %d twice, or %v", l.Generation, err)
			}
			seen[l.Generation] = true
		})
	}
	wg.Wait()
	if l := check("spa_other", true); l.Generation != 9 {
		t.Errorf("generation = %d, want 9", l.Generation)
	}
}
