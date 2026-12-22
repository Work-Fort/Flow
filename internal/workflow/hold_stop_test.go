// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// pausedWorkerHold holds wi_a while its attempt runs in VM vm_a and has Nexus
// report the VM paused, so the hold is paused_unconfirmed.
func pausedWorkerHold(t *testing.T, f *queueFixture) *domain.Hold {
	t.Helper()
	ctx := context.Background()
	if err := f.store.PutHoldAttempt(ctx, domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_a", SpawnAttemptID: "spa_old", VMID: "vm_a", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h := holdWorker(t, f.svc, "wi_a")
	paused, err := f.svc.NexusHoldEvent(ctx, "vm_a", "paused", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: h.ID})
	if err != nil || paused.State != domain.HoldPausedUnconfirmed {
		t.Fatalf("paused: %+v %v", paused, err)
	}
	return paused
}

// After a paused_unconfirmed hold is released, nothing starts for the worker
// until Nexus reports its VM stopped; then it starts once, with a new spawn
// attempt.
func TestHold_PausedUnconfirmedReleaseWaitsForVMStop(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	ctx := context.Background()
	h := pausedWorkerHold(t, f)
	f.start(t, "wi_a", domain.PriorityNormal)
	releaseHold(t, f.svc, h)

	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("started before the VM stopped: %v", f.ll.attempts)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateHeld || info.SpawnQueue == nil {
		t.Fatalf("info = %+v", info)
	}
	if a, err := f.store.GetHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_wi_a"); err != nil || !a.AwaitStop {
		t.Fatalf("attempt = %+v %v", a, err)
	}
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if err := f.svc.NexusVMStopped(ctx, "vm_other"); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("started before its VM stopped: %v", f.ll.attempts)
	}

	if err := f.svc.NexusVMStopped(ctx, "vm_a"); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "started", f.ll.started, "wi_a")
	a, err := f.store.GetHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_wi_a")
	if err != nil || a.AwaitStop || a.SpawnAttemptID == "" || a.SpawnAttemptID == "spa_old" {
		t.Fatalf("attempt after start = %+v %v", a, err)
	}
	// A repeated stop event starts nothing more.
	if err := f.svc.NexusVMStopped(ctx, "vm_a"); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// A worker event (exited or reaped) for the VM counts as the stop too.
func TestHold_PausedUnconfirmedReleaseWorkerEvent(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	h := pausedWorkerHold(t, f)
	f.start(t, "wi_a", domain.PriorityNormal)
	releaseHold(t, f.svc, h)
	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("started before the VM stopped: %v", f.ll.attempts)
	}
	f.svc.HandleWorkerEvent(context.Background(), domain.WorkerEvent{Type: domain.WorkerEventExited, VMID: "vm_a", Timestamp: time.Now()})
	f.svc.WaitWorkers()
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// A hold released before it was paused starts the worker at once.
func TestHold_ReleaseNotPausedStartsAtOnce(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	if err := f.store.PutHoldAttempt(context.Background(), domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_a", SpawnAttemptID: "spa_old", VMID: "vm_a", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h := holdWorker(t, f.svc, "wi_a")
	f.start(t, "wi_a", domain.PriorityNormal)
	releaseHold(t, f.svc, h)
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// Without a stop event, Flow reads the VM from Nexus with a backoff: a paused
// VM or a failed read keeps the worker waiting; a stopped VM lets exactly one
// start through, with a new spawn attempt.
func TestHold_PausedUnconfirmedReleaseVMReadFallback(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	f.svc.WithHoldStopPoll(10 * time.Second)
	ctx := context.Background()
	h := pausedWorkerHold(t, f)
	setVM := func(state string) {
		f.l.mu.Lock()
		f.l.status["wi_a"] = domain.WorkerStatus{WorkItemID: "wi_a", VMID: "vm_a", State: state}
		f.l.mu.Unlock()
	}
	reads := 0
	f.l.afterInspect = func() { reads++ }
	setVM("paused")
	f.start(t, "wi_a", domain.PriorityNormal)
	releaseHold(t, f.svc, h)
	reads = 0

	now := time.Now()
	f.svc.PollAwaitedVMStops(ctx, now)
	if reads != 1 || slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("paused VM: reads=%d attempts=%v", reads, f.ll.attempts)
	}
	// Not due yet: no read.
	f.svc.PollAwaitedVMStops(ctx, now.Add(5*time.Second))
	if reads != 1 {
		t.Fatalf("read before the backoff ran out: %d", reads)
	}
	// Nexus can't be read: still waiting.
	f.l.mu.Lock()
	f.l.inspectErr = domain.ErrRuntimeUnavailable
	f.l.mu.Unlock()
	f.svc.PollAwaitedVMStops(ctx, now.Add(10*time.Second))
	if reads != 2 || slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("unreadable VM: reads=%d attempts=%v", reads, f.ll.attempts)
	}
	// The delay doubled to 20s.
	f.svc.PollAwaitedVMStops(ctx, now.Add(25*time.Second))
	if reads != 2 {
		t.Fatalf("read before the doubled backoff ran out: %d", reads)
	}
	f.l.mu.Lock()
	f.l.inspectErr = nil
	f.l.mu.Unlock()
	setVM("stopped")
	f.svc.PollAwaitedVMStops(ctx, now.Add(30*time.Second))
	wantIDs(t, "started", f.ll.started, "wi_a")
	a, err := f.store.GetHoldAttempt(ctx, domain.HoldTargetWorker, "wkr_wi_a")
	if err != nil || a.AwaitStop || a.SpawnAttemptID == "" || a.SpawnAttemptID == "spa_old" {
		t.Fatalf("attempt after start = %+v %v", a, err)
	}
	// Nothing waits any more: no further reads, no further start.
	reads = 0
	f.svc.PollAwaitedVMStops(ctx, now.Add(time.Hour))
	if reads != 0 {
		t.Fatalf("read after the wait ended: %d", reads)
	}
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// A VM that Nexus no longer knows counts as stopped.
func TestHold_PausedUnconfirmedReleaseVMGone(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	ctx := context.Background()
	h := pausedWorkerHold(t, f)
	f.l.vanish("wi_a")
	f.start(t, "wi_a", domain.PriorityNormal)
	releaseHold(t, f.svc, h)
	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("started before the VM read: %v", f.ll.attempts)
	}
	f.svc.PollAwaitedVMStops(ctx, time.Now())
	wantIDs(t, "started", f.ll.started, "wi_a")
}
