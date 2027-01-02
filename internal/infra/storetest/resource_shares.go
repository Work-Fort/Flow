// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunResourceShares runs the contract tests of the resource share records.
func RunResourceShares(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	now := time.Now().UTC()
	wake := func(id string) *domain.AgentWake {
		return &domain.AgentWake{WakeID: id, AgentID: "agt_1", Reason: domain.WakeReasonResourceShare, FiredAt: now, ExpiresAt: now.Add(time.Hour)}
	}
	key := func(version string) domain.ResourceShareKey {
		return domain.ResourceShareKey{SourceService: "service-nexus", ResourceID: "rdev_1", RecipientAgentID: "agt_1", Version: version}
	}
	pending := func(want ...string) {
		t.Helper()
		list, err := s.ListPendingAgentWakes(ctx, "agt_1", 0, now)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, w := range list {
			got = append(got, w.WakeID)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("pending = %v, want %v", got, want)
		}
	}
	record := func(r *domain.ResourceShareRecord, err error) *domain.ResourceShareRecord {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	// The first share stores its wake, a repeated one doesn't.
	if r := record(s.EnqueueResourceShare(ctx, key("v1"), wake("wak_s1"))); r.SharedWakeID != "wak_s1" || r.RevokedAt != nil {
		t.Fatalf("first share = %+v", r)
	}
	if r := record(s.EnqueueResourceShare(ctx, key("v1"), wake("wak_s2"))); r.SharedWakeID != "wak_s1" {
		t.Fatalf("second share = %+v", r)
	}
	record(s.EnqueueResourceShare(ctx, key("v2"), wake("wak_s3")))
	pending("wak_s1", "wak_s3")

	// A taken wake ID leaves no record behind.
	if _, err := s.EnqueueResourceShare(ctx, key("v3"), wake("wak_s1")); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("taken wake ID: %v", err)
	}
	if r := record(s.EnqueueResourceShare(ctx, key("v3"), wake("wak_s4"))); r.SharedWakeID != "wak_s4" {
		t.Fatalf("share after a taken wake ID = %+v", r)
	}

	// A revocation cancels only the wake of its own version.
	if r := record(s.RevokeResourceShare(ctx, key("v1"), nil)); r.SharedWakeID != "wak_s1" || r.RevokedWakeID != "" || r.RevokedAt == nil {
		t.Fatalf("revocation = %+v", r)
	}
	pending("wak_s3", "wak_s4")
	online := wake("wak_r1")
	online.OnlineOnly = true
	if r := record(s.RevokeResourceShare(ctx, key("v1"), online)); r.RevokedWakeID != "wak_r1" {
		t.Fatalf("revocation with a wake = %+v", r)
	}
	if r := record(s.RevokeResourceShare(ctx, key("v1"), wake("wak_r2"))); r.RevokedWakeID != "wak_r1" {
		t.Fatalf("repeated revocation = %+v", r)
	}
	pending("wak_s3", "wak_s4", "wak_r1")
	if w, err := s.GetAgentWake(ctx, "wak_r1"); err != nil || !w.OnlineOnly {
		t.Fatalf("online-only wake = %+v, %v", w, err)
	}

	// A share that comes after its revocation stores nothing.
	record(s.RevokeResourceShare(ctx, key("v4"), nil))
	if r := record(s.EnqueueResourceShare(ctx, key("v4"), wake("wak_late"))); r.SharedWakeID != "" || r.RevokedAt == nil {
		t.Fatalf("late share = %+v", r)
	}

	// Wakes that start nobody don't count as waiting for a start.
	for _, id := range []string{"wak_s3", "wak_s4"} {
		if _, err := s.AckAgentWake(ctx, id, now); err != nil {
			t.Fatal(err)
		}
	}
	pending("wak_r1")
	if agents, err := s.ListAgentsWithPendingWakes(ctx, now); err != nil || len(agents) != 0 {
		t.Fatalf("agents to start = %v, %v", agents, err)
	}

	// Concurrent calls with one key store one wake.
	var wg sync.WaitGroup
	var stored atomic.Int32
	for i := range 8 {
		wg.Go(func() {
			id := fmt.Sprintf("wak_c%d", i)
			r, err := s.EnqueueResourceShare(ctx, key("v5"), wake(id))
			if err != nil {
				t.Error(err)
			} else if r.SharedWakeID == id {
				stored.Add(1)
			}
		})
	}
	wg.Wait()
	if stored.Load() != 1 {
		t.Fatalf("%d concurrent shares stored a wake", stored.Load())
	}

	// Purging by age; the wakes' own purge leaves the records alone.
	if _, err := s.PurgeAgentWakes(ctx, now.Add(2*time.Hour), now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if r := record(s.EnqueueResourceShare(ctx, key("v2"), wake("wak_again"))); r.SharedWakeID != "wak_s3" {
		t.Fatalf("share after the wakes are purged = %+v", r)
	}
	if n, err := s.PurgeResourceShares(ctx, now.Add(-time.Hour)); err != nil || n != 0 {
		t.Fatalf("purged %d recent records, %v", n, err)
	}
	if n, err := s.PurgeResourceShares(ctx, time.Now().Add(time.Hour)); err != nil || n != 5 {
		t.Fatalf("purged %d records, want 5, %v", n, err)
	}
}
