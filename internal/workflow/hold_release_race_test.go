// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// slowHoldVM is a Nexus with one VM. Like Nexus, holding the held VM returns
// its current hold, and a release needs the current generation. A hold takes
// effect at once, but its answer waits for answer.
type slowHoldVM struct {
	asked  chan string   // the hold ID of each hold request
	answer chan struct{} // one receive per hold answer

	mu       sync.Mutex
	held     bool
	gen      uint32
	releases int
}

func newSlowHoldVM() *slowHoldVM {
	return &slowHoldVM{asked: make(chan string, 10), answer: make(chan struct{}, 10)}
}

func (n *slowHoldVM) HoldVM(ctx context.Context, _ string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error) {
	n.mu.Lock()
	if !n.held {
		n.held = true
		n.gen++
	}
	vh := &nexusv1.VmHold{Held: true, Generation: n.gen, HoldId: req.GetHoldId()}
	n.mu.Unlock()
	n.asked <- req.GetHoldId()
	select {
	case <-n.answer:
		return vh, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n *slowHoldVM) ReleaseVM(_ context.Context, _ string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.releases++
	if !n.held || req.GetGeneration() != n.gen {
		return nil, fmt.Errorf("%w: hold_generation", domain.ErrInvalidState)
	}
	n.held = false
	return &nexusv1.VmHold{Generation: n.gen}, nil
}

func (n *slowHoldVM) state() (held bool, gen uint32, releases int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.held, n.gen, n.releases
}

func (n *slowHoldVM) wantAsked(t *testing.T, h *domain.Hold) {
	t.Helper()
	select {
	case id := <-n.asked:
		if id != h.ID {
			t.Fatalf("nexus was asked to hold for %s, want %s", id, h.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("nexus was never asked to hold for %s", h.ID)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func newSlowHoldService(t *testing.T, store domain.Store) (*Service, *slowHoldVM) {
	t.Helper()
	vm := newSlowHoldVM()
	if err := store.PutHoldAttempt(context.Background(), domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_wk", SpawnAttemptID: "spa_1", VMID: "vm-1", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	return New(store, nil, evaluators.New()).WithHoldVM(vm).WithHoldConfirmWindow(time.Hour), vm
}

// A hold released before Nexus answered its hold request is released in Nexus
// once the answer arrives, exactly once.
func TestHold_ReleasedWhileNexusHoldInFlight(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		svc, vm := newSlowHoldService(t, store)
		h := holdWorker(t, svc, "wi_wk")
		vm.wantAsked(t, h)
		releaseHold(t, svc, h)
		vm.answer <- struct{}{}
		waitUntil(t, "the VM to be released", func() bool { held, _, _ := vm.state(); return !held })
		time.Sleep(50 * time.Millisecond) // give a second release a chance to show
		if _, _, n := vm.state(); n != 1 {
			t.Fatalf("nexus releases = %d, want 1", n)
		}
	})
}

// A VM paused by Nexus tells Flow the Nexus generation before the hold
// request is answered. A release in between knows what to release, so the late
// answer must not release the VM a second time.
func TestHold_ReleasedAfterPauseWhileNexusHoldInFlight(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		svc, vm := newSlowHoldService(t, store)
		h := holdWorker(t, svc, "wi_wk")
		vm.wantAsked(t, h)
		paused, err := svc.NexusHoldEvent(context.Background(), "vm-1", "paused", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: h.ID})
		if err != nil || paused.State != domain.HoldPausedUnconfirmed {
			t.Fatalf("paused event: %+v %v", paused, err)
		}
		releaseHold(t, svc, h)
		vm.answer <- struct{}{}
		waitUntil(t, "the VM to be released", func() bool { held, _, _ := vm.state(); return !held })
		time.Sleep(50 * time.Millisecond) // give a second release a chance to show
		if _, _, n := vm.state(); n != 1 {
			t.Fatalf("nexus releases = %d, want 1", n)
		}
	})
}

// A new hold placed while the released one still waits for Nexus keeps the VM
// held: the late release only ends the old Nexus hold.
func TestHold_NextHoldSurvivesLateRelease(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		svc, vm := newSlowHoldService(t, store)
		first := holdWorker(t, svc, "wi_wk")
		vm.wantAsked(t, first)
		releaseHold(t, svc, first)
		second := holdWorker(t, svc, "wi_wk")
		vm.answer <- struct{}{}
		vm.wantAsked(t, second)
		vm.answer <- struct{}{}
		waitUntil(t, "the second hold's delivery", func() bool {
			got, err := store.GetHold(context.Background(), second.ID)
			return err == nil && got.VM.Status == "held"
		})
		if held, gen, n := vm.state(); !held || gen != 2 || n != 1 {
			t.Fatalf("nexus held=%v generation=%d releases=%d, want held, 2, 1", held, gen, n)
		}
		releaseHold(t, svc, second)
		waitUntil(t, "the VM to be released", func() bool { held, _, _ := vm.state(); return !held })
	})
}

// A new hold that reached Nexus before the last one's release shares its Nexus
// hold, so that release leaves the VM held.
func TestHold_NextHoldTakesOverNexusHold(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		svc, vm := newSlowHoldService(t, store)
		ctx := context.Background()
		delivered := func(h *domain.Hold) *domain.Hold {
			t.Helper()
			vm.wantAsked(t, h)
			vm.answer <- struct{}{}
			var got *domain.Hold
			waitUntil(t, "the delivery", func() bool {
				var err error
				got, err = store.GetHold(ctx, h.ID)
				return err == nil && got.VM.Status == "held"
			})
			return got
		}
		first := delivered(holdWorker(t, svc, "wi_wk"))
		// Released in the store only: its Nexus release comes late.
		released, err := store.ReleaseHold(ctx, first.ID, first.Generation, domain.HoldActor{}, domain.HoldActor{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		second := delivered(holdWorker(t, svc, "wi_wk"))
		if err := svc.releaseNexusVM(ctx, released); err != nil {
			t.Fatal(err)
		}
		if held, _, n := vm.state(); !held || n != 0 {
			t.Fatalf("nexus held=%v releases=%d, want held, 0", held, n)
		}
		releaseHold(t, svc, second)
		waitUntil(t, "the VM to be released", func() bool { held, _, _ := vm.state(); return !held })
	})
}
