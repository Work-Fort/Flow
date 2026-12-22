// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunHolds runs the HoldStore contract tests: one open hold per target,
// generations that grow and are never reused, and refused releases.
func RunHolds(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	alice := domain.HoldActor{ID: "u1", Username: "alice", Kind: "user", Subject: "u1"}
	svc := domain.HoldActor{Username: "adjutant", Kind: "service"}
	newHold := func(id, kind, target string) *domain.Hold {
		now := time.Now()
		return &domain.Hold{ID: id, TargetKind: kind, TargetID: target, State: domain.HoldAccepted, Actor: alice,
			Delegate: svc, Reason: "look", Origin: domain.HoldOriginFlow, CreatedAt: now, UpdatedAt: now}
	}

	if _, err := s.ActiveHold(ctx, "worker", "wkr_wi_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ActiveHold without a hold = %v, want ErrNotFound", err)
	}
	h1, created, err := s.CreateHold(ctx, newHold("hld_1", "worker", "wkr_wi_1"))
	if err != nil || !created || h1.Generation != 1 || h1.State != domain.HoldAccepted {
		t.Fatalf("CreateHold = %+v, %v, %v", h1, created, err)
	}
	// Idempotent while open.
	again, created, err := s.CreateHold(ctx, newHold("hld_2", "worker", "wkr_wi_1"))
	if err != nil || created || again.ID != "hld_1" || again.Generation != 1 {
		t.Fatalf("second CreateHold = %+v, %v, %v; want hld_1 again", again, created, err)
	}
	if _, err := s.GetHold(ctx, "hld_2"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetHold of the refused create = %v, want ErrNotFound", err)
	}
	got, err := s.GetHold(ctx, "hld_1")
	if err != nil || got.Actor != alice || got.Delegate != svc || got.Reason != "look" || got.Origin != "flow" || got.ReleasedAt != nil {
		t.Fatalf("GetHold = %+v, %v", got, err)
	}
	// Other targets count on their own.
	other, created, err := s.CreateHold(ctx, newHold("hld_3", "agent", "ag_1"))
	if err != nil || !created || other.Generation != 1 {
		t.Fatalf("CreateHold of another target = %+v, %v, %v", other, created, err)
	}

	var hc *domain.HoldConflictError
	if _, err := s.ReleaseHold(ctx, "hld_1", 2, alice, domain.HoldActor{}, time.Now()); !errors.As(err, &hc) || hc.Code != domain.HoldConflictStaleGeneration {
		t.Fatalf("ReleaseHold with a stale generation = %v", err)
	}
	if _, err := s.ReleaseHold(ctx, "hld_x", 1, alice, domain.HoldActor{}, time.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ReleaseHold of an unknown hold = %v", err)
	}
	rel, err := s.ReleaseHold(ctx, "hld_1", 1, alice, svc, time.Now())
	if err != nil || rel.State != domain.HoldReleased || rel.ReleasedAt == nil || rel.ReleasedBy != alice || rel.ReleasedDelegate != svc {
		t.Fatalf("ReleaseHold = %+v, %v", rel, err)
	}
	if _, err := s.ReleaseHold(ctx, "hld_1", 1, alice, domain.HoldActor{}, time.Now()); !errors.As(err, &hc) || hc.Code != domain.HoldConflictAlreadyReleased || hc.Hold.ID != "hld_1" {
		t.Fatalf("second ReleaseHold = %v", err)
	}
	if _, err := s.ActiveHold(ctx, "worker", "wkr_wi_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ActiveHold after release = %v, want ErrNotFound", err)
	}
	// The next hold gets the next generation.
	h2, created, err := s.CreateHold(ctx, newHold("hld_4", "worker", "wkr_wi_1"))
	if err != nil || !created || h2.Generation != 2 {
		t.Fatalf("CreateHold after release = %+v, %v, %v; want generation 2", h2, created, err)
	}
	if act, err := s.ActiveHold(ctx, "worker", "wkr_wi_1"); err != nil || act.ID != "hld_4" {
		t.Fatalf("ActiveHold = %+v, %v", act, err)
	}

	// Concurrent creates make one hold.
	var wg sync.WaitGroup
	ids := make(chan string, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, _, err := s.CreateHold(ctx, newHold("hld_c"+string(rune('a'+i)), "agent", "ag_c"))
			if err != nil {
				t.Errorf("concurrent CreateHold: %v", err)
				return
			}
			ids <- h.ID
		}()
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		seen[id] = true
	}
	if len(seen) != 1 {
		t.Errorf("concurrent creates made holds %v, want one", seen)
	}
}
