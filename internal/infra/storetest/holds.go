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
	alice := domain.HoldActor{ID: "u1", Username: "alice", Kind: "user", Subject: "u1", Issuer: "https://id.example.com/"}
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

// RunHoldDelivery runs the contract tests of UpdateHold and the hold
// attempts.
func RunHoldDelivery(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	now := time.Now()
	h, _, err := s.CreateHold(ctx, &domain.Hold{ID: "hld_d", TargetKind: "worker", TargetID: "wkr_wi_d", State: domain.HoldAccepted,
		Origin: domain.HoldOriginFlow, AttemptID: "worker:spa_1/vm_1", CreatedAt: now, UpdatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	gen := uint32(5)
	got, err := s.UpdateHold(ctx, h.ID, h.Generation, func(h *domain.Hold) (bool, error) {
		at := time.Now().UTC()
		h.State, h.UpdatedAt = domain.HoldHolding, at
		h.Runner = domain.HoldDelivery{Status: "holding", UpdatedAt: &at}
		h.VM = domain.HoldDelivery{Status: "held", VMGeneration: &gen}
		return true, nil
	})
	if err != nil || got.State != domain.HoldHolding || got.Runner.Status != "holding" || got.VM.VMGeneration == nil || *got.VM.VMGeneration != 5 {
		t.Fatalf("UpdateHold = %+v, %v", got, err)
	}
	// Concurrent updates all land.
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.UpdateHold(ctx, h.ID, h.Generation, func(h *domain.Hold) (bool, error) {
				h.Reason = ""
				h.Runner.Detail += string(rune('a' + i))
				h.UpdatedAt = time.Now()
				return true, nil
			})
			if err != nil {
				t.Errorf("concurrent UpdateHold: %v", err)
			}
		}()
	}
	wg.Wait()
	if got, _ := s.GetHold(ctx, h.ID); len(got.Runner.Detail) != 4 {
		t.Errorf("after concurrent updates detail = %q, want 4 letters", got.Runner.Detail)
	}
	var hc *domain.HoldConflictError
	if _, err := s.UpdateHold(ctx, h.ID, h.Generation+1, func(*domain.Hold) (bool, error) { return true, nil }); !errors.As(err, &hc) || hc.Code != domain.HoldConflictStaleGeneration {
		t.Errorf("stale UpdateHold = %v", err)
	}
	if _, err := s.ReleaseHold(ctx, h.ID, h.Generation, domain.HoldActor{Username: "alice"}, domain.HoldActor{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateHold(ctx, h.ID, h.Generation, func(*domain.Hold) (bool, error) { return true, nil }); !errors.As(err, &hc) || hc.Code != domain.HoldConflictAlreadyReleased {
		t.Errorf("UpdateHold after release = %v", err)
	}

	if _, err := s.GetHoldAttempt(ctx, "worker", "wkr_wi_d"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetHoldAttempt without one = %v", err)
	}
	for _, a := range []domain.HoldAttempt{
		{TargetKind: "worker", TargetID: "wkr_wi_d", SpawnAttemptID: "spa_1", VMID: "vm_1", UpdatedAt: now},
		{TargetKind: "worker", TargetID: "wkr_wi_d", SpawnAttemptID: "spa_2", VMID: "vm_2", UpdatedAt: now.Add(time.Second)},
		{TargetKind: "agent", TargetID: "agt_1", IncarnationID: "inc_1", UpdatedAt: now},
	} {
		if err := s.PutHoldAttempt(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if a, err := s.GetHoldAttempt(ctx, "worker", "wkr_wi_d"); err != nil || a.Key() != "worker:spa_2/vm_2" {
		t.Errorf("GetHoldAttempt = %+v, %v", a, err)
	}
	if a, err := s.HoldAttemptByVM(ctx, "vm_2"); err != nil || a.TargetID != "wkr_wi_d" {
		t.Errorf("HoldAttemptByVM = %+v, %v", a, err)
	}
	if _, err := s.HoldAttemptByVM(ctx, "vm_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("HoldAttemptByVM of a replaced VM = %v", err)
	}
	if a, err := s.GetHoldAttempt(ctx, "agent", "agt_1"); err != nil || a.Key() != "agent:inc_1" {
		t.Errorf("agent attempt = %+v, %v", a, err)
	}

	// AwaitStop is stored and a new attempt clears it.
	if a, err := s.GetHoldAttempt(ctx, "worker", "wkr_wi_d"); err != nil || a.AwaitStop {
		t.Errorf("new attempt awaits a stop: %+v, %v", a, err)
	}
	waiting := domain.HoldAttempt{TargetKind: "worker", TargetID: "wkr_wi_d", SpawnAttemptID: "spa_2", VMID: "vm_2", AwaitStop: true, UpdatedAt: now.Add(2 * time.Second)}
	if err := s.PutHoldAttempt(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	if a, err := s.HoldAttemptByVM(ctx, "vm_2"); err != nil || !a.AwaitStop {
		t.Errorf("AwaitStop not stored: %+v, %v", a, err)
	}
	if list, err := s.ListHoldAttemptsAwaitingStop(ctx); err != nil || len(list) != 1 || list[0].Key() != "worker:spa_2/vm_2" || !list[0].AwaitStop {
		t.Errorf("attempts awaiting a stop = %+v, %v", list, err)
	}
	if err := s.PutHoldAttempt(ctx, domain.HoldAttempt{TargetKind: "worker", TargetID: "wkr_wi_d", SpawnAttemptID: "spa_3", VMID: "vm_3", UpdatedAt: now.Add(3 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if a, err := s.GetHoldAttempt(ctx, "worker", "wkr_wi_d"); err != nil || a.AwaitStop || a.Key() != "worker:spa_3/vm_3" {
		t.Errorf("a new attempt kept AwaitStop: %+v, %v", a, err)
	}
	if list, err := s.ListHoldAttemptsAwaitingStop(ctx); err != nil || len(list) != 0 {
		t.Errorf("attempts awaiting a stop after a new attempt = %+v, %v", list, err)
	}
}
