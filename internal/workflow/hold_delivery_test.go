// SPDX-License-Identifier: Apache-2.0
package workflow_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// fakeHoldVM is a Nexus VM hold API.
type fakeHoldVM struct {
	mu       sync.Mutex
	held     map[string]*nexusv1.HoldVmRequest
	released []*nexusv1.ReleaseVmRequest
	gen      uint32
}

func (f *fakeHoldVM) HoldVM(_ context.Context, vmID string, req *nexusv1.HoldVmRequest) (*nexusv1.VmHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]*nexusv1.HoldVmRequest{}
	}
	f.gen++
	f.held[vmID] = req
	return &nexusv1.VmHold{Held: true, Generation: f.gen, HoldId: req.GetHoldId()}, nil
}

func (f *fakeHoldVM) ReleaseVM(_ context.Context, vmID string, req *nexusv1.ReleaseVmRequest) (*nexusv1.VmHold, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.released = append(f.released, req)
	delete(f.held, vmID)
	return &nexusv1.VmHold{Generation: req.GetGeneration()}, nil
}

func (f *fakeHoldVM) heldReq(vmID string) *nexusv1.HoldVmRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[vmID]
}

func (f *fakeHoldVM) releases() []*nexusv1.ReleaseVmRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*nexusv1.ReleaseVmRequest(nil), f.released...)
}

var person = domain.HoldActor{ID: "u1", Username: "kaz", Kind: "user", Subject: "u1"}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func workerHold(t *testing.T, window time.Duration) (*workflow.Service, domain.Store, *fakeHoldVM, *domain.Hold) {
	t.Helper()
	svc, store := newSvc(t)
	vm := &fakeHoldVM{}
	svc.WithHoldVM(vm).WithHoldConfirmWindow(window)
	ctx := context.Background()
	if err := store.PutHoldAttempt(ctx, domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_1", SpawnAttemptID: "spa_1", VMID: "vm_1", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h, created, err := svc.CreateHold(ctx, workflow.CreateHoldInput{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_1", Reason: "look", Actor: person,
	})
	if err != nil || !created {
		t.Fatalf("create: %v %v", created, err)
	}
	if h.AttemptID != "worker:spa_1/vm_1" {
		t.Fatalf("attempt = %q", h.AttemptID)
	}
	return svc, store, vm, h
}

// The runner never answers: Nexus is held anyway, and the hold goes partial
// after the confirm window.
func TestHoldDelivery_RunnerSilent(t *testing.T) {
	svc, store, vm, h := workerHold(t, 100*time.Millisecond)
	ctx := context.Background()
	eventually(t, "the Nexus hold", func() bool { return vm.heldReq("vm_1") != nil })
	if got := vm.heldReq("vm_1").GetHoldId(); got != h.ID {
		t.Fatalf("nexus hold_id = %q, want %q", got, h.ID)
	}
	eventually(t, "partial", func() bool {
		got, _ := store.GetHold(ctx, h.ID)
		return got.State == domain.HoldPartial && got.VM.Status == "held" && got.VM.VMGeneration != nil
	})
	// A late confirmation still counts.
	got, err := svc.ApplyRunnerAck(ctx, workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: h.AttemptID, Status: "quiesced"})
	if err != nil || got.State != domain.HoldQuiesced {
		t.Fatalf("late quiesced: %v %v", got, err)
	}
}

func TestHoldDelivery_RunnerStates(t *testing.T) {
	svc, _, _, h := workerHold(t, time.Hour)
	ctx := context.Background()
	ack := workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: h.AttemptID}
	for _, step := range []struct{ status, want string }{
		{"accepted", domain.HoldAccepted}, {"holding", domain.HoldHolding}, {"quiesced", domain.HoldQuiesced}, {"holding", domain.HoldQuiesced},
	} {
		ack.Status = step.status
		got, err := svc.ApplyRunnerAck(ctx, ack)
		if err != nil || got.State != step.want {
			t.Fatalf("%s: state %v err %v, want %s", step.status, got, err, step.want)
		}
	}
	ack.Status = "released"
	if _, err := svc.ApplyRunnerAck(ctx, ack); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("runner release: %v", err)
	}
}

func TestHoldDelivery_StaleGenerationAndAttempt(t *testing.T) {
	svc, store, vm, h := workerHold(t, time.Hour)
	ctx := context.Background()
	var hc *domain.HoldConflictError
	_, err := svc.ApplyRunnerAck(ctx, workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation + 1, Attempt: h.AttemptID, Status: "holding"})
	if !errors.As(err, &hc) || hc.Code != domain.HoldConflictStaleGeneration {
		t.Fatalf("stale generation: %v", err)
	}
	_, err = svc.ApplyRunnerAck(ctx, workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: "worker:spa_old/vm_0", Status: "holding"})
	if !errors.As(err, &hc) || hc.Code != domain.HoldConflictAttemptMismatch {
		t.Fatalf("attempt mismatch: %v", err)
	}
	if got, _ := store.GetHold(ctx, h.ID); got.State != domain.HoldAccepted {
		t.Fatalf("a refused ack changed the hold: %s", got.State)
	}
	// Release with a stale generation is refused; the right one releases
	// Nexus without a thaw.
	eventually(t, "the Nexus hold", func() bool {
		got, _ := store.GetHold(ctx, h.ID)
		return got.VM.VMGeneration != nil
	})
	if _, err := svc.ReleaseHold(ctx, h.ID, h.Generation+1, person, domain.HoldActor{}); !errors.As(err, &hc) {
		t.Fatalf("stale release: %v", err)
	}
	if _, err := svc.ReleaseHold(ctx, h.ID, h.Generation, person, domain.HoldActor{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the Nexus release", func() bool { return len(vm.releases()) == 1 })
	if r := vm.releases()[0]; r.GetResume() || r.GetGeneration() != 1 {
		t.Fatalf("release = %+v", r)
	}
	_, err = svc.ApplyRunnerAck(ctx, workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: h.AttemptID, Status: "holding"})
	if !errors.As(err, &hc) || hc.Code != domain.HoldConflictAlreadyReleased {
		t.Fatalf("ack after release: %v", err)
	}
}

func TestHoldDelivery_NexusPauseWon(t *testing.T) {
	svc, _, _, h := workerHold(t, time.Hour)
	ctx := context.Background()
	got, err := svc.NexusHoldEvent(ctx, "vm_1", "paused", &nexusv1.VmHold{Held: true, Generation: 1, HoldId: h.ID})
	if err != nil || got.State != domain.HoldPausedUnconfirmed {
		t.Fatalf("paused: %v %v", got, err)
	}
	got, err = svc.ApplyRunnerAck(ctx, workflow.RunnerAck{HoldID: h.ID, Generation: h.Generation, Attempt: h.AttemptID, Status: "quiesced"})
	if err != nil || got.State != domain.HoldPausedUnconfirmed {
		t.Fatalf("ack while paused: %v %v", got, err)
	}
}

func TestHoldDelivery_NexusOrigin(t *testing.T) {
	svc, store := newSvc(t)
	vm := &fakeHoldVM{}
	svc.WithHoldVM(vm).WithHoldConfirmWindow(time.Hour)
	ctx := context.Background()
	if err := store.PutHoldAttempt(ctx, domain.HoldAttempt{
		TargetKind: domain.HoldTargetWorker, TargetID: "wkr_wi_2", SpawnAttemptID: "spa_2", VMID: "vm_2", UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	h, err := svc.NexusHoldEvent(ctx, "vm_2", "held", &nexusv1.VmHold{Held: true, Generation: 7, Principal: "ops", Reason: "maint"})
	if err != nil || h.Origin != domain.HoldOriginNexus || h.Actor.Username != "ops" || !h.Open() {
		t.Fatalf("nexus hold: %+v %v", h, err)
	}
	// Releasing in Flow releases in Nexus; the record stays open.
	got, err := svc.ReleaseHold(ctx, h.ID, h.Generation, person, domain.HoldActor{})
	if err != nil || !got.Open() {
		t.Fatalf("release: %+v %v", got, err)
	}
	if r := vm.releases(); len(r) != 1 || r[0].GetGeneration() != 7 || r[0].GetResume() {
		t.Fatalf("nexus release = %+v", r)
	}
	// A release of another Nexus generation changes nothing.
	if got, _ := svc.NexusHoldEvent(ctx, "vm_2", "released", &nexusv1.VmHold{Generation: 6}); !got.Open() {
		t.Fatal("released by a stale Nexus generation")
	}
	got, err = svc.NexusHoldEvent(ctx, "vm_2", "released", &nexusv1.VmHold{Generation: 7, Principal: "ops"})
	if err != nil || got.Open() {
		t.Fatalf("nexus released: %+v %v", got, err)
	}
}

func TestHoldDelivery_LongPollWakes(t *testing.T) {
	svc, _ := newSvc(t)
	svc.WithHoldConfirmWindow(time.Hour)
	ctx := context.Background()
	done := make(chan *domain.Hold, 1)
	go func() {
		h, _ := svc.WaitActiveHold(ctx, domain.HoldTargetAgent, "agt_1", 5*time.Second)
		done <- h
	}()
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	created, _, err := svc.CreateHold(ctx, workflow.CreateHoldInput{TargetKind: domain.HoldTargetAgent, TargetID: "agt_1", Actor: person})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case h := <-done:
		if h == nil || h.ID != created.ID || time.Since(start) > 2*time.Second {
			t.Fatalf("long-poll answered %v", h)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("long-poll did not wake")
	}
	// Waiting on the hold answers once it is released.
	go func() {
		h, _ := svc.WaitHold(ctx, created.ID, 5*time.Second)
		done <- h
	}()
	time.Sleep(50 * time.Millisecond)
	if _, err := svc.ReleaseHold(ctx, created.ID, created.Generation, person, domain.HoldActor{}); err != nil {
		t.Fatal(err)
	}
	if h := <-done; h == nil || h.State != domain.HoldReleased {
		t.Fatalf("hold wait answered %v", h)
	}
}
