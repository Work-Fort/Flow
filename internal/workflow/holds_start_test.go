// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

var testHolder = domain.HoldActor{ID: "u_kaz", Username: "kaz", Kind: "user", Subject: "u_kaz"}

func holdTarget(t *testing.T, svc *Service, kind, id string) *domain.Hold {
	t.Helper()
	h, created, err := svc.CreateHold(context.Background(), CreateHoldInput{TargetKind: kind, TargetID: id, Reason: "test", Actor: testHolder})
	if err != nil || !created {
		t.Fatalf("hold %s:%s: created=%v err=%v", kind, id, created, err)
	}
	return h
}

func holdWorker(t *testing.T, svc *Service, itemID string) *domain.Hold {
	t.Helper()
	return holdTarget(t, svc, domain.HoldTargetWorker, "wkr_"+itemID)
}

func releaseHold(t *testing.T, svc *Service, h *domain.Hold) {
	t.Helper()
	if _, err := svc.ReleaseHold(context.Background(), h.ID, h.Generation, testHolder, domain.HoldActor{}); err != nil {
		t.Fatalf("release %s: %v", h.ID, err)
	}
}

// A start on entering a worker step (also from reject or rework) waits for
// the release, and worker inspect and the list show it as held.
func TestHold_TransitionStartWaitsForRelease(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	h := holdWorker(t, f.svc, "wi_a")
	f.start(t, "wi_a", domain.PriorityNormal)

	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("held worker was started: %v", f.ll.attempts)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateHeld || info.SpawnQueue == nil {
		t.Fatalf("info = %+v", info)
	}
	list, err := f.svc.ListWorkers(context.Background(), ListWorkersFilter{})
	if err != nil || !slices.ContainsFunc(list, func(w WorkerInfo) bool { return w.WorkItemID == "wi_a" && w.State == WorkerStateHeld }) {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if got := f.step(t, "wi_a"); got != "stp_df_in_progress" {
		t.Fatalf("item moved to %s", got)
	}
	// A pass for other reasons leaves it alone.
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if slices.Contains(f.ll.attempts, "wi_a") {
		t.Fatalf("held worker started by a queue pass: %v", f.ll.attempts)
	}

	releaseHold(t, f.svc, h)
	wantIDs(t, "started", f.ll.started, "wi_a")
	if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning || info.SpawnQueue != nil {
		t.Fatalf("after release: %+v", info)
	}
}

func (f *queueFixture) step(t *testing.T, id string) string {
	t.Helper()
	w, err := f.store.GetWorkItem(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return w.CurrentStepID
}

// A start sent back by rework waits too.
func TestHold_ReworkStartWaitsForRelease(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	f.move(t, "wi_wk", "trn_df_review")
	h := holdWorker(t, f.svc, "wi_wk")
	// What the rework transition runs once it is authorized (see rework_pr_test.go).
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	item, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	item.CurrentStepID = "stp_df_in_progress"
	if err := f.store.UpdateWorkItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	f.svc.reconcileWorkerMove(builtinDualForgeSDLCTemplate(), inst, item, "stp_df_local_review", "stp_df_in_progress", "trn_df_review_rework")
	f.svc.WaitWorkers()
	if slices.Contains(f.ll.attempts, "wi_wk") {
		t.Fatalf("held worker started on rework: %v", f.ll.attempts)
	}
	if info := f.info(t, "wi_wk"); info.State != WorkerStateHeld {
		t.Fatalf("info = %+v", info)
	}
	releaseHold(t, f.svc, h)
	wantIDs(t, "started", f.ll.started, "wi_wk")
}

// A start that already waits for a slot is not started or retried while held.
func TestHold_QueuedStartAndRetries(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal) // the slot is taken: queued
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaiting {
		t.Fatalf("info = %+v", info)
	}
	h := holdWorker(t, f.svc, "wi_a")
	f.ll.attempts = nil
	f.move(t, "wi_wk", "trn_df_review") // frees the slot
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if len(f.ll.attempts) != 0 {
		t.Fatalf("attempts while held: %v", f.ll.attempts)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateHeld {
		t.Fatalf("info = %+v", info)
	}
	// An attempt made directly (a retry timer, a requeue) is refused too.
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil {
		t.Fatal(err)
	}
	if got := f.svc.attemptQueuedSpawn(context.Background(), q); got != spawnDropped || len(f.ll.attempts) != 0 {
		t.Fatalf("attempt = %v, attempts %v", got, f.ll.attempts)
	}
	releaseHold(t, f.svc, h)
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// flow items worker restart is refused while held and works after release.
func TestHold_RestartRefused(t *testing.T) {
	f := newQueueFixture(t, false)
	h := holdWorker(t, f.svc, "wi_wk")
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_wk", "kaz"); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("restart while held: %v", err)
	}
	f.svc.WaitWorkers()
	if len(f.ll.attempts) != 0 {
		t.Fatalf("attempts %v", f.ll.attempts)
	}
	if info := f.info(t, "wi_wk"); info.State != domain.WorkerStateRunning || info.PendingTeardown {
		t.Fatalf("held worker touched: %+v", info)
	}
	releaseHold(t, f.svc, h)
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_wk", "kaz"); err != nil {
		t.Fatalf("restart after release: %v", err)
	}
	f.svc.WaitWorkers()
	wantIDs(t, "started", f.ll.started, "wi_wk")
}

// auto_start leaves a held item in its step and starts it after the release.
func TestHold_AutoStartSkipsHeld(t *testing.T) {
	f := newAutoStartFixture(t, `{"auto_start":true}`)
	h := holdWorker(t, f.svc, "wi_a")
	f.add(t, "wi_a", nil)
	f.notStarted(t, "wi_a")
	if f.spawns() != 0 {
		t.Fatalf("spawns = %d", f.spawns())
	}
	releaseHold(t, f.svc, h)
	f.svc.CheckAutoStart(context.Background(), "ins_wk")
	f.svc.WaitAutoStart()
	f.started(t, "wi_a")
}

// A local agent start answers held and touches no container.
func TestHold_StartAgentHeld(t *testing.T) {
	svc, rt := newAgentService(t)
	rt.running["ag_1"] = false
	h := holdTarget(t, svc, domain.HoldTargetAgent, "ag_1")
	res, err := svc.StartAgent(context.Background(), "ag_1", &domain.AgentWakeSpec{Cores: 1})
	if err != nil || res.Status != domain.WakeStatusHeld || rt.running["ag_1"] || len(rt.created) != 0 {
		t.Fatalf("held start: %+v %v running=%v", res, err, rt.running["ag_1"])
	}
	releaseHold(t, svc, h)
	if res, err := svc.StartAgent(context.Background(), "ag_1", nil); err != nil || res.Status != domain.WakeStatusWaking {
		t.Fatalf("after release: %+v %v", res, err)
	}
}

// A worker requeued after its provider rejected its key is not started while
// held, even once a new key arrives; the release starts it.
func TestHold_RequeuedStartWaits(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.startWith(t, "wi_a", "", `{}`)
	h := holdWorker(t, f.svc, "wi_a")
	f.die("wi_a", 77) // rejected key: requeued
	f.ll.started = nil
	f.newKey(t, p, "key-good")
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if slices.Contains(f.ll.started, "wi_a") {
		t.Fatalf("held worker started after the requeue: %v", f.ll.started)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateHeld {
		t.Fatalf("info = %+v", info)
	}
	releaseHold(t, f.svc, h)
	wantIDs(t, "started", f.ll.started, "wi_a")
}
