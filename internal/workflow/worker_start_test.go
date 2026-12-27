// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// newStartFixture has wi_wk in its worker step without a worker.
func newStartFixture(t *testing.T) *livenessFixture {
	t.Helper()
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.setStep(t, "stp_df_in_progress")
	return f
}

func (f *livenessFixture) setStep(t *testing.T, step string) {
	t.Helper()
	ctx := context.Background()
	item, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	item.CurrentStepID = step
	if err := f.store.UpdateWorkItem(ctx, item); err != nil {
		t.Fatal(err)
	}
}

// leaveStart stores the record of a start that a Flow process was running when
// it stopped.
func (f *livenessFixture) leaveStart(t *testing.T, at time.Time) {
	t.Helper()
	if err := f.store.PutQueuedSpawn(context.Background(), &domain.QueuedSpawn{
		WorkItemID: "wi_wk", InstanceID: "ins_wk", WaitingFor: domain.SpawnWaitStart,
		Token: "old-process", QueuedAt: at, NextRetryAt: at,
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *livenessFixture) startRecord(t *testing.T) *domain.QueuedSpawn {
	t.Helper()
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_wk")
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return q
}

func (f *livenessFixture) spawnedPayloads(t *testing.T) []map[string]any {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkerSpawned)})
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, e := range evs {
		var p map[string]any
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// hookLauncher runs before before each spawn.
type hookLauncher struct {
	*inspectingLauncher
	before func()
}

func (l *hookLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.before()
	return l.inspectingLauncher.SpawnWorker(ctx, spec)
}

func TestWorkerStart_StoredWhileItRuns(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	var during *domain.QueuedSpawn
	var state string
	f.svc.workers.launcher = &hookLauncher{inspectingLauncher: f.l, before: func() {
		during = f.startRecord(t)
		info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
		if err != nil {
			t.Error(err)
			return
		}
		state = info.State
	}}
	f.transition(t, "trn_df_start")
	if during == nil || during.WaitingFor != domain.SpawnWaitStart {
		t.Fatalf("record during the start = %+v, want a start record", during)
	}
	if state != WorkerStateStartPending {
		t.Fatalf("state during the start = %q, want %q", state, WorkerStateStartPending)
	}
	if q := f.startRecord(t); q != nil {
		t.Fatalf("record after the start = %+v, want none", q)
	}
	if n := len(f.spawnedPayloads(t)); n != 1 {
		t.Fatalf("worker_spawned = %d, want 1", n)
	}
}

func TestWorkerStart_FailedStartLeavesNoRecord(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.l.spawnErr = errors.New("image not permitted")
	f.transition(t, "trn_df_start")
	if q := f.startRecord(t); q != nil {
		t.Fatalf("record = %+v, want none", q)
	}
	if info, _ := f.svc.InspectItemWorker(context.Background(), "wi_wk"); info.State != "spawn_failed" {
		t.Fatalf("state = %s, want spawn_failed", info.State)
	}
}

// Flow stopped at each point of a start; after the restart there is exactly
// one running worker and one worker_spawned.
func TestWorkerStart_ResumedAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		vm      string // state of the VM Flow left; "" for none
		adopted bool
	}{
		{name: "before the VM was created"},
		{name: "VM created, not started", vm: "created"},
		{name: "VM started, event not stored", vm: domain.WorkerStateRunning, adopted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStartFixture(t)
			f.leaveStart(t, time.Now().Add(-time.Second))
			if tc.vm != "" {
				f.l.set(func() {
					f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", VMName: "worker-wi_wk", State: tc.vm}
				})
				if info, _ := f.svc.InspectItemWorker(context.Background(), "wi_wk"); info.State != WorkerStateStartPending {
					t.Fatalf("state before the restart = %s, want %s", info.State, WorkerStateStartPending)
				}
			}

			f.svc = f.newService()
			startupPass(f.svc)

			if q := f.startRecord(t); q != nil {
				t.Fatalf("record = %+v, want none", q)
			}
			spawned := f.spawnedPayloads(t)
			if len(spawned) != 1 {
				t.Fatalf("worker_spawned = %v, want 1", spawned)
			}
			if adopted, _ := spawned[0]["adopted"].(bool); adopted != tc.adopted {
				t.Fatalf("adopted = %v, want %v", adopted, tc.adopted)
			}
			if info, _ := f.svc.InspectItemWorker(context.Background(), "wi_wk"); info.State != domain.WorkerStateRunning {
				t.Fatalf("state = %s, want running", info.State)
			}
			if len(f.l.teardowns) != 0 {
				t.Fatalf("teardowns = %v, want none", f.l.teardowns)
			}
			// The liveness sweep now looks after it.
			f.l.kill("wi_wk", 1, "oom")
			f.svc.SweepWorkerLiveness(context.Background())
			if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerExited]; n != 1 {
				t.Fatalf("worker_exited = %d, want 1", n)
			}
		})
	}
}

// startupPass is what RunWorkerReconciler does first after a restart.
func startupPass(s *Service) {
	s.ReconcileWorkerTeardowns(context.Background(), true)
	s.retryQueuedSpawns(spawnWake{all: true})
}

func TestWorkerStart_OutcomeStoredBeforeStop(t *testing.T) {
	f := newStartFixture(t)
	f.leaveStart(t, time.Now().Add(-time.Second))
	f.svc.workerSpawned(context.Background(), nil, domain.WorkerSpec{WorkItemID: "wi_wk", InstanceID: "ins_wk"}, "", domain.WorkerHandle{VMName: "worker-wi_wk"}, false)
	f.l.set(func() {
		f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", State: domain.WorkerStateRunning}
	})

	f.svc = f.newService()
	startupPass(f.svc)
	if q := f.startRecord(t); q != nil {
		t.Fatalf("record = %+v, want none", q)
	}
	if n := len(f.spawnedPayloads(t)); n != 1 || len(f.l.spawns) != 0 {
		t.Fatalf("worker_spawned = %d, spawns = %d; want 1 and 0", n, len(f.l.spawns))
	}
}

func TestWorkerStart_NotWantedAfterRestart(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(*testing.T, *livenessFixture){
		"item left the step": func(t *testing.T, f *livenessFixture) { f.setStep(t, "stp_df_done") },
		"operator stop": func(t *testing.T, f *livenessFixture) {
			if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		},
		"item moved on": func(t *testing.T, f *livenessFixture) { f.transition(t, "trn_df_review") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newStartFixture(t)
			f.leaveStart(t, time.Now().Add(-time.Second))
			f.l.set(func() { f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", State: "created"} })

			f.svc = f.newService()
			leave(t, f)
			startupPass(f.svc)

			if q := f.startRecord(t); q != nil {
				t.Fatalf("record = %+v, want none", q)
			}
			if len(f.l.spawns) != 0 || len(f.spawnedPayloads(t)) != 0 {
				t.Fatalf("spawns = %d, want none", len(f.l.spawns))
			}
			if len(f.l.teardowns) == 0 {
				t.Fatal("the VM and clones the start left were not removed")
			}
			if _, err := f.l.InspectWorker(ctx, "wi_wk", ""); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("worker still exists: %v", err)
			}
			if _, err := f.store.GetWorkerTeardown(ctx, "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
				t.Fatalf("teardown record: %v, want none", err)
			}
		})
	}
}

// lookupHookStore runs before once, before the first teardown lookup.
type lookupHookStore struct {
	domain.Store
	before func()
}

func (s *lookupHookStore) GetWorkerTeardown(ctx context.Context, id string) (*domain.WorkerTeardown, error) {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
	return s.Store.GetWorkerTeardown(ctx, id)
}

// inspectHook runs after once, after the first inspection.
type inspectHook struct {
	domain.WorkerInspector
	after func()
}

func (i *inspectHook) InspectWorker(ctx context.Context, itemID, node string) (domain.WorkerStatus, error) {
	st, err := i.WorkerInspector.InspectWorker(ctx, itemID, node)
	if f := i.after; f != nil {
		i.after = nil
		f()
	}
	return st, err
}

// An operator stops the worker while its start is being run again after a
// restart: the start ends there, and only the stop's teardown runs.
func TestWorkerStart_StoppedWhileResumed(t *testing.T) {
	ctx := context.Background()
	for name, hook := range map[string]func(s *Service, stop func()){
		"before the teardown lookup": func(s *Service, stop func()) {
			s.store = &lookupHookStore{Store: s.store, before: stop}
		},
		"before the launch": func(s *Service, stop func()) {
			s.workers.inspector = &inspectHook{WorkerInspector: s.workers.inspector, after: stop}
		},
		"during a launch that fails": func(s *Service, stop func()) {
			l := s.workers.launcher.(*inspectingLauncher)
			l.spawnErr = errors.New("image not permitted")
			s.workers.launcher = &hookLauncher{inspectingLauncher: l, before: stop}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newStartFixture(t)
			f.leaveStart(t, time.Now().Add(-time.Second))
			f.l.set(func() { f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", State: "created"} })

			f.svc = f.newService()
			f.svc.workers.sync = false // the stop's teardown queues behind the start
			stopped := false
			hook(f.svc, func() {
				stopped = true
				if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
					t.Error(err)
				}
			})
			f.svc.retryQueuedSpawns(spawnWake{all: true})
			f.svc.WaitWorkers()

			if !stopped {
				t.Fatal("the stop did not run during the start")
			}
			if n := len(f.spawnedPayloads(t)); n != 0 {
				t.Fatalf("worker_spawned = %d, want none", n)
			}
			f.l.set(func() {
				if len(f.l.status) != 0 {
					t.Errorf("workers = %v, want none", f.l.status)
				}
			})
			if f.l.spawnErr == nil && len(f.l.spawns) != 0 {
				t.Fatalf("spawns = %d: the stopped worker was started", len(f.l.spawns))
			}
			if len(f.l.teardowns) != 1 {
				t.Fatalf("teardowns = %v, want the stop's only", f.l.teardowns)
			}
			if q := f.startRecord(t); q != nil {
				t.Fatalf("record = %+v, want none", q)
			}
			if info, _ := f.svc.InspectItemWorker(ctx, "wi_wk"); info.State != "stopped" || info.PendingTeardown {
				t.Fatalf("state = %s, pending teardown = %v; want stopped", info.State, info.PendingTeardown)
			}
			if msgs := f.chat.all(); len(msgs) != 0 {
				t.Fatalf("notices = %v, want none", msgs)
			}
		})
	}
}

// Flow stops right after it stored an operator's stop: the restart removes the
// worker and does not run its start again.
func TestWorkerStart_StopStoredBeforeRestart(t *testing.T) {
	f := newStartFixture(t)
	f.leaveStart(t, time.Now().Add(-time.Second))
	f.l.set(func() { f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", State: "created"} })
	f.svc.supersedeStart(context.Background(), &domain.WorkerTeardown{WorkItemID: "wi_wk", InstanceID: "ins_wk", SaveWork: true})

	f.svc = f.newService()
	startupPass(f.svc)
	if len(f.l.spawns) != 0 || len(f.l.teardowns) != 1 {
		t.Fatalf("spawns = %d, teardowns = %v; want only one teardown", len(f.l.spawns), f.l.teardowns)
	}
}

// A teardown that was outstanding when the start was requested runs first and
// does not drop the start.
func TestWorkerStart_StaleTeardownRunsFirst(t *testing.T) {
	ctx := context.Background()
	f := newStartFixture(t)
	item, err := f.store.GetWorkItem(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	f.svc.putTeardown(ctx, item, "", false)
	f.leaveStart(t, time.Now())

	f.svc = f.newService()
	startupPass(f.svc)
	if len(f.l.teardowns) != 1 || len(f.l.spawns) != 1 {
		t.Fatalf("teardowns = %v, spawns = %d; want one each", f.l.teardowns, len(f.l.spawns))
	}
	if q := f.startRecord(t); q != nil {
		t.Fatalf("record = %+v, want none", q)
	}
}

func TestWorkerStart_RestartKeepsRecordUntilDone(t *testing.T) {
	ctx := context.Background()
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	var during *domain.QueuedSpawn
	f.svc.workers.launcher = &hookLauncher{inspectingLauncher: f.l, before: func() { during = f.startRecord(t) }}
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if during == nil || during.WaitingFor != domain.SpawnWaitStart {
		t.Fatalf("record during the new start = %+v", during)
	}
	if q := f.startRecord(t); q != nil {
		t.Fatalf("record = %+v, want none", q)
	}
}

func TestWorkerStart_LeftoverWaitsForSlot(t *testing.T) {
	f := newStartFixture(t)
	f.leaveStart(t, time.Now())
	f.l.spawnErr = &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity}
	f.svc = f.newService()
	startupPass(f.svc)
	q := f.startRecord(t)
	if q == nil || q.WaitingFor != domain.SpawnWaitSlot || q.Attempts != 1 {
		t.Fatalf("record = %+v, want a start waiting for a slot", q)
	}
	if info, _ := f.svc.InspectItemWorker(context.Background(), "wi_wk"); info.State != WorkerStateWaiting {
		t.Fatalf("state = %s", info.State)
	}
	if msgs := f.chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], "free worker slot") {
		t.Fatalf("notices = %v", msgs)
	}
}

func TestWorkerStart_LeftoverRetriedWhileRuntimeIsDown(t *testing.T) {
	f := newStartFixture(t)
	f.leaveStart(t, time.Now())
	f.l.spawnErr = domain.ErrRuntimeUnavailable
	f.svc = f.newService()
	startupPass(f.svc)
	q := f.startRecord(t)
	if q == nil || q.WaitingFor != domain.SpawnWaitStart || q.Attempts != 1 {
		t.Fatalf("record = %+v, want a start to retry", q)
	}
	if msgs := f.chat.all(); len(msgs) != 0 {
		t.Fatalf("notices = %v, want none yet", msgs)
	}
	f.l.spawnErr = nil
	f.svc.workers.now = func() time.Time { return time.Now().Add(time.Hour) }
	f.svc.retryQueuedSpawns(spawnWake{})
	if q := f.startRecord(t); q != nil || len(f.spawnedPayloads(t)) != 1 {
		t.Fatalf("record = %+v, want the worker started", q)
	}
}

func TestWorkerStart_SlowStartNotice(t *testing.T) {
	f := newStartFixture(t)
	clock := time.Now()
	f.svc.workers.now = func() time.Time { return clock }
	// A start that this process runs, e.g. one that hangs in the runtime.
	f.svc.putStart(domain.WorkerSpec{WorkItemID: "wi_wk", InstanceID: "ins_wk"})

	f.svc.retryQueuedSpawns(spawnWake{all: true})
	clock = clock.Add(DefaultWorkerStartNoticeAfter - time.Second)
	f.svc.retryQueuedSpawns(spawnWake{})
	if msgs := f.chat.all(); len(msgs) != 0 {
		t.Fatalf("notices = %v, want none yet", msgs)
	}
	for range 3 {
		clock = clock.Add(time.Minute)
		f.svc.retryQueuedSpawns(spawnWake{})
	}
	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "has not started 6m0s after it was requested") || !strings.Contains(msgs[0], "flow items worker inspect wi_wk") {
		t.Fatalf("notices = %v, want one", msgs)
	}
	if len(f.l.spawns) != 0 {
		t.Fatalf("spawns = %d: a start this process runs was run again", len(f.l.spawns))
	}
}
