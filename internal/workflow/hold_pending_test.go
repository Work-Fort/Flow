// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// recordingHoldVM is a Nexus VM hold API that records what it is asked.
type recordingHoldVM struct {
	mu       sync.Mutex
	held     []string // "<vm>:<hold>"
	released []string // "<vm>"
}

func (r *recordingHoldVM) HoldVM(_ context.Context, vmID string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held = append(r.held, vmID+":"+req.GetHoldId())
	return &nexusv1.VmHold{Held: true, Generation: 1, HoldId: req.GetHoldId()}, nil
}

func (r *recordingHoldVM) ReleaseVM(_ context.Context, vmID string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.released = append(r.released, vmID)
	return &nexusv1.VmHold{Generation: req.GetGeneration()}, nil
}

func (r *recordingHoldVM) holds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.held)
}

// wantHeldOnce waits for h to reach Nexus as the hold of vm-1, exactly once.
func wantHeldOnce(t *testing.T, store domain.Store, vm *recordingHoldVM, h *domain.Hold) *domain.Hold {
	t.Helper()
	var got *domain.Hold
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var err error
		if got, err = store.GetHold(context.Background(), h.ID); err != nil {
			t.Fatal(err)
		}
		if got.VM.Status == "held" && got.VM.VMGeneration != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hold never reached Nexus: hold %+v, nexus %v", got, vm.holds())
		}
	}
	time.Sleep(50 * time.Millisecond) // give a second delivery a chance to show
	if holds := vm.holds(); !slices.Equal(holds, []string{"vm-1:" + h.ID}) {
		t.Fatalf("nexus holds = %v, want one of vm-1", holds)
	}
	a, err := store.GetHoldAttempt(context.Background(), h.TargetKind, h.TargetID)
	if err != nil || a.VMID != "vm-1" || got.AttemptID != a.Key() {
		t.Fatalf("hold attempt = %q, current attempt %+v (%v)", got.AttemptID, a, err)
	}
	return got
}

// newHoldFixture starts wi_wk through a launcher that runs during while Nexus
// creates the VM, before Flow knows it.
func newHoldFixture(t *testing.T, store domain.Store, during func(*Service)) (*livenessFixture, *recordingHoldVM) {
	t.Helper()
	f := &livenessFixture{workerFixture: newWorkerFixtureOn(t, store, `{}`, `{"combine_repo":"flow"}`, false), l: newInspectingLauncher(), chat: &recordingChat{}}
	vm := &recordingHoldVM{}
	f.svc = New(store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).WithHoldVM(vm).WithHoldConfirmWindow(time.Hour)
	f.svc.WithWorkers(&hookLauncher{inspectingLauncher: f.l, before: func() { during(f.svc) }}, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	f.svc.workers.sync, f.svc.workers.lastLogSettle = true, time.Millisecond
	return f, vm
}

// A hold placed while Nexus creates the worker's VM reaches Nexus once Flow
// knows the VM, and its release releases the VM.
func TestHold_PlacedDuringSpawnReachesNexus(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		var h *domain.Hold
		f, vm := newHoldFixture(t, store, func(svc *Service) { h = holdWorker(t, svc, "wi_wk") })
		f.transition(t, "trn_df_start")
		got := wantHeldOnce(t, store, vm, h)
		if got.State != domain.HoldAccepted {
			t.Fatalf("state = %s", got.State)
		}
		// Nexus pausing the VM and the release work as for any other hold.
		ctx := context.Background()
		if p, err := f.svc.NexusHoldEvent(ctx, "vm-1", "paused", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: h.ID}); err != nil || p.State != domain.HoldPausedUnconfirmed {
			t.Fatalf("paused: %+v %v", p, err)
		}
		releaseHold(t, f.svc, h)
		if a, err := store.GetHoldAttempt(ctx, h.TargetKind, h.TargetID); err != nil || !a.AwaitStop {
			t.Fatalf("the VM stop is not awaited: %+v %v", a, err)
		}
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			vm.mu.Lock()
			released := slices.Clone(vm.released)
			vm.mu.Unlock()
			if slices.Equal(released, []string{"vm-1"}) {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("nexus releases = %v", released)
			}
		}
	})
}

// A hold that still names the previous attempt moves to the new one: what the
// old attempt reported says nothing about the new VM.
func TestHold_PlacedDuringRespawnMovesToNewVM(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		var h *domain.Hold
		f, vm := newHoldFixture(t, store, func(svc *Service) {
			old := domain.HoldAttempt{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_wk", SpawnAttemptID: "spa_old", UpdatedAt: time.Now()}
			if err := store.PutHoldAttempt(ctx, old); err != nil {
				t.Fatal(err)
			}
			h = holdWorker(t, svc, "wi_wk")
			if q, err := svc.ApplyRunnerAck(ctx, RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: old.Key(), Status: "quiesced"}); err != nil || q.State != domain.HoldQuiesced {
				t.Fatalf("old attempt's ack: %+v %v", q, err)
			}
		})
		f.transition(t, "trn_df_start")
		if got := wantHeldOnce(t, store, vm, h); got.State != domain.HoldAccepted || got.Runner.Status != "" {
			t.Fatalf("hold kept the old attempt's state: %+v", got)
		}
	})
}

// A hold released before the VM exists never reaches Nexus.
func TestHold_ReleasedDuringSpawnNeverReachesNexus(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f, vm := newHoldFixture(t, store, func(svc *Service) { releaseHold(t, svc, holdWorker(t, svc, "wi_wk")) })
		f.transition(t, "trn_df_start")
		time.Sleep(50 * time.Millisecond)
		if holds := vm.holds(); len(holds) != 0 {
			t.Fatalf("nexus holds = %v", holds)
		}
	})
}

// createHoldStore runs before right before a hold is stored and after right
// after it, when they are set.
type createHoldStore struct {
	domain.Store
	before, after func()
}

func (s *createHoldStore) CreateHold(ctx context.Context, h *domain.Hold) (*domain.Hold, bool, error) {
	if s.before != nil {
		s.before()
	}
	stored, created, err := s.Store.CreateHold(ctx, h)
	if s.after != nil {
		s.after()
	}
	return stored, created, err
}

// The VM is recorded after the hold read the target's attempt, but before the
// hold is stored: the spawn sees no hold yet, so the hold finds the VM itself.
func TestHold_VMRecordedWhileHoldIsCreated(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f, vm := newHoldFixture(t, store, func(*Service) {})
		f.svc.store = &createHoldStore{Store: store, before: func() { f.transition(t, "trn_df_start") }}
		wantHeldOnce(t, store, vm, holdWorker(t, f.svc, "wi_wk"))
	})
}

// The hold is stored while Nexus creates the VM, and the spawn then gives it the
// VM before the hold's creation looks for one: only the spawn delivers it.
func TestHold_SpawnMovesHoldWhileItIsCreated(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		stored, done := make(chan struct{}), make(chan *domain.Hold, 1)
		f, vm := newHoldFixture(t, store, func(svc *Service) {
			go func() {
				h, _, err := svc.CreateHold(context.Background(), CreateHoldInput{TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_wk", Reason: "test"})
				if err != nil {
					t.Error(err)
				}
				done <- h
			}()
			<-stored
		})
		f.svc.store = &createHoldStore{Store: store, after: func() {
			close(stored)
			for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
				if h, err := store.ActiveHold(context.Background(), domain.HoldTargetWorker, "wkr_wi_wk"); err == nil && h.AttemptID != "" {
					return
				}
			}
			t.Error("the spawn never gave the hold its VM")
		}}
		f.transition(t, "trn_df_start")
		if h := <-done; h != nil {
			wantHeldOnce(t, store, vm, h)
		}
	})
}
