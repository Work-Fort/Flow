// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// errNexusDown is what the Nexus driver returns for a refused connection.
var errNexusDown = fmt.Errorf("look up drive \"flow-state\": nexus get: dial tcp http://n1: connect: connection refused: %w", domain.ErrRuntimeUnavailable)

// newDownFixture has free slots, but the start of wi_a cannot reach Nexus.
func newDownFixture(t *testing.T) *queueFixture {
	t.Helper()
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	f.ll.fail["wi_a"] = errNexusDown
	return f
}

// retryAfter lets d pass and runs a timed queue pass.
func (f *queueFixture) retryAfter(d time.Duration) {
	f.clock = f.clock.Add(d)
	f.svc.retryQueuedSpawns(spawnWake{})
}

func (f *queueFixture) wantDown(t *testing.T, attempts int) {
	t.Helper()
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingRuntime || info.SpawnQueue == nil || info.SpawnQueue.Attempts != attempts ||
		info.SpawnQueue.Reason != "Nexus unreachable, retrying" || info.SpawnQueue.Position != 0 || !strings.Contains(info.SpawnQueue.LastError, "connection refused") {
		t.Fatalf("info = %+v, queue = %+v, want %d attempts", info, info.SpawnQueue, attempts)
	}
}

func TestRuntimeDown_StartIsQueuedAndStartsLater(t *testing.T) {
	f := newDownFixture(t)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.wantDown(t, 1)

	// It holds nobody back.
	f.start(t, "wi_b", domain.PriorityNormal)
	wantIDs(t, "started", f.ll.started, "wi_b")

	f.ll.attempts = nil
	f.retryAfter(28 * time.Second)
	wantIDs(t, "attempts before the retry time", f.ll.attempts)
	f.retryAfter(2 * time.Second)
	f.wantDown(t, 2)

	delete(f.ll.fail, "wi_a")
	f.retryAfter(time.Minute)
	if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning || info.SpawnQueue != nil {
		t.Fatalf("after Nexus is back: %+v", info)
	}
	types := auditTypes(t, f.store, "ins_wk")
	if types[domain.AuditEventWorkerSpawnQueued] != 1 || types[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Fatalf("audits = %v", types)
	}
	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "Nexus unreachable, retrying") || strings.Contains(msgs[0], "slot") || strings.Contains(msgs[0], "n1") {
		t.Fatalf("notices = %v", msgs)
	}
}

func TestRuntimeDown_GivesUpAfterLimit(t *testing.T) {
	f := newDownFixture(t)
	f.start(t, "wi_a", domain.PriorityNormal)
	began := f.clock
	f.restartFlow(false) // the limit also counts across a restart
	for f.clock.Sub(began) < runtimeDownLimit-time.Minute {
		f.retryAfter(time.Minute)
		if s := f.info(t, "wi_a").State; s != WorkerStateWaitingRuntime {
			t.Fatalf("state after %s = %s", f.clock.Sub(began), s)
		}
	}
	for range 6 {
		f.retryAfter(time.Minute)
	}
	info := f.info(t, "wi_a")
	if info.State != "spawn_failed" || info.SpawnQueue != nil || !strings.Contains(info.LastSpawnError, "Nexus unreachable for 30 minutes") || !strings.Contains(info.LastSpawnError, "connection refused") {
		t.Fatalf("info = %+v", info)
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != 1 {
		t.Fatalf("worker_spawn_failed audits = %d, want 1", n)
	}
	if msgs := f.chat.all(); len(msgs) != 2 || !strings.Contains(msgs[1], "failed to start") {
		t.Fatalf("notices = %v", msgs)
	}
}

// A start that was not tried for long, e.g. while Flow was down, gets the whole time again.
func TestRuntimeDown_LongGapStartsTheLimitAgain(t *testing.T) {
	f := newDownFixture(t)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.retryAfter(3 * time.Hour)
	f.wantDown(t, 2)
	f.retryAfter(20 * time.Minute)
	f.wantDown(t, 3)
	f.retryAfter(15 * time.Minute)
	if s := f.info(t, "wi_a").State; s != "spawn_failed" {
		t.Fatalf("state = %s", s)
	}
}

// The time that a start waited for its turn does not count.
func TestRuntimeDown_WhenItsTurnComes(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_b", domain.PriorityNormal)
	f.start(t, "wi_a", domain.PriorityNormal)
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil {
		t.Fatal(err)
	}
	q.Attempts, q.LastError = 0, "" // it waited behind wi_b and was not tried
	if err := f.store.UpdateQueuedSpawn(context.Background(), q); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(2 * time.Hour)
	f.ll.limit, f.ll.fail["wi_a"] = 10, errNexusDown
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	f.wantDown(t, 1)
	f.retryAfter(time.Minute)
	f.wantDown(t, 2)
}

func TestRuntimeDown_ThenFull(t *testing.T) {
	f := newDownFixture(t)
	f.start(t, "wi_a", domain.PriorityNormal)
	delete(f.ll.fail, "wi_a")
	f.ll.limit = 1
	f.retryAfter(time.Minute)
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaiting || info.SpawnQueue.Position != 1 {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	if msgs := f.chat.all(); len(msgs) != 2 || !strings.Contains(msgs[1], "free worker slot") {
		t.Fatalf("notices = %v", msgs)
	}
}

func TestRuntimeDown_RefusalsFailRightAway(t *testing.T) {
	for name, refusal := range map[string]error{
		"400": fmt.Errorf("nexus rejected: bad image: %w", domain.ErrValidation),
		"403": errors.New("create worker vm: nexus http 403: image not permitted"),
	} {
		t.Run(name, func(t *testing.T) {
			f := newDownFixture(t)
			f.start(t, "wi_a", domain.PriorityNormal)
			f.ll.fail["wi_a"], f.ll.fail["wi_b"] = refusal, refusal
			f.start(t, "wi_b", domain.PriorityNormal) // on the first attempt
			f.retryAfter(time.Minute)                 // on a retry
			for _, id := range []string{"wi_a", "wi_b"} {
				if info := f.info(t, id); info.State != "spawn_failed" || info.SpawnQueue != nil {
					t.Fatalf("%s = %+v", id, info)
				}
			}
		})
	}
}

func TestRuntimeDown_StopEndsTheWait(t *testing.T) {
	f := newDownFixture(t)
	f.start(t, "wi_a", domain.PriorityNormal)
	if _, err := f.svc.StopItemWorker(context.Background(), "wi_a", "alice"); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "queue", f.queued(t))
}

// newStaleFixture has a running worker for wi_a that cannot be removed, because
// Nexus is down. stillDown is how many more teardown attempts fail.
func newStaleFixture(t *testing.T, stillDown int) *queueFixture {
	t.Helper()
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	f.start(t, "wi_a", domain.PriorityNormal)
	f.ll.started, f.l.teardowns = nil, nil
	for range stillDown {
		f.l.teardownErrs = append(f.l.teardownErrs, errNexusDown)
	}
	f.l.inspectErr = errNexusDown
	return f
}

func (f *queueFixture) nexusBack() { f.l.teardownErrs, f.l.inspectErr = nil, nil }

func (f *queueFixture) restartWorker(t *testing.T) {
	t.Helper()
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "alice"); err != nil {
		t.Fatal(err)
	}
}

func (f *queueFixture) teardown(t *testing.T) *domain.WorkerTeardown {
	t.Helper()
	rec, err := f.store.GetWorkerTeardown(context.Background(), "wi_a")
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func TestRuntimeDown_RestartWaitsForTeardown(t *testing.T) {
	for name, back := range map[string]func(*queueFixture){
		"the start's retry removes the old worker": func(f *queueFixture) { f.retryAfter(time.Minute) },
		"the teardown's retry removes it":          func(f *queueFixture) { f.svc.ReconcileWorkerTeardowns(context.Background(), true) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newStaleFixture(t, 1000)
			f.restartWorker(t)
			f.wantDown(t, 1)

			// Neither retry loses the start or starts a second worker.
			f.svc.ReconcileWorkerTeardowns(context.Background(), true)
			f.wantDown(t, 1)
			f.retryAfter(30 * time.Second)
			f.wantDown(t, 2)
			wantIDs(t, "started while the old worker may run", f.ll.started)

			f.nexusBack()
			back(f)
			wantIDs(t, "started", f.ll.started, "wi_a")
			if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning || info.SpawnQueue != nil || info.PendingTeardown {
				t.Fatalf("after Nexus is back: %+v", info)
			}
			types := auditTypes(t, f.store, "ins_wk")
			if types[domain.AuditEventWorkerSpawnQueued] != 1 || types[domain.AuditEventWorkerSpawnFailed] != 0 {
				t.Fatalf("audits = %v", types)
			}
			if msgs := f.chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], "Nexus unreachable, retrying") {
				t.Fatalf("notices = %v", msgs)
			}
		})
	}
}

func TestRuntimeDown_ReworkWaitsForTeardown(t *testing.T) {
	f := newStaleFixture(t, 1000)
	f.move(t, "wi_a", "trn_df_review")
	f.move(t, "wi_a", "trn_df_gate")
	if _, err := f.svc.RejectItem(context.Background(), RejectRequest{WorkItemID: "wi_a", AgentID: "reviewer", Comment: "again"}); err != nil {
		t.Fatal(err)
	}
	f.wantDown(t, 1)
	f.nexusBack()
	f.retryAfter(time.Minute)
	wantIDs(t, "started", f.ll.started, "wi_a")
}

// The start's retries do not use up those of the teardown.
func TestRuntimeDown_WaitForTeardownGivesUpAfterLimit(t *testing.T) {
	f := newStaleFixture(t, 1000)
	f.restartWorker(t)
	attempts := f.teardown(t).Attempts
	for range 35 {
		f.retryAfter(time.Minute)
	}
	info := f.info(t, "wi_a")
	if info.SpawnQueue != nil || !strings.Contains(info.LastSpawnError, "Nexus unreachable for 30 minutes") || !strings.Contains(info.LastSpawnError, "awaiting teardown") {
		t.Fatalf("info = %+v", info)
	}
	if rec := f.teardown(t); rec == nil || rec.Wedged || rec.Attempts != attempts {
		t.Fatalf("teardown = %+v, want %d attempts", rec, attempts)
	}
	wantIDs(t, "started", f.ll.started)
}

func TestRuntimeDown_TeardownRefusedFailsTheStart(t *testing.T) {
	f := newStaleFixture(t, 2)
	f.restartWorker(t)
	f.wantDown(t, 1)
	f.l.teardownErrs = []error{errors.New("delete vm: nexus http 403: not permitted")}
	f.retryAfter(time.Minute)
	if info := f.info(t, "wi_a"); info.SpawnQueue != nil || !strings.Contains(info.LastSpawnError, "403") {
		t.Fatalf("info = %+v", info)
	}
	wantIDs(t, "started", f.ll.started)
}

// A stop is newer than the queued start, whose old worker it still removes.
func TestRuntimeDown_StopEndsTheWaitForTeardown(t *testing.T) {
	f := newStaleFixture(t, 1000)
	f.restartWorker(t)
	if _, err := f.svc.StopItemWorker(context.Background(), "wi_a", "alice"); err != nil {
		t.Fatal(err)
	}
	wantIDs(t, "queue", f.queued(t))
	f.nexusBack()
	f.svc.ReconcileWorkerTeardowns(context.Background(), true)
	f.retryAfter(time.Minute)
	if rec := f.teardown(t); rec != nil {
		t.Fatalf("teardown = %+v", rec)
	}
	wantIDs(t, "started", f.ll.started)
}

// The wait also survives a restart of Flow, whose first pass tries everything.
func TestRuntimeDown_WaitForTeardownSurvivesFlowRestart(t *testing.T) {
	f := newStaleFixture(t, 1000)
	f.restartWorker(t)
	f.restartFlow(false)
	f.svc.ReconcileWorkerTeardowns(context.Background(), true)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	f.wantDown(t, 2)
	f.nexusBack()
	f.retryAfter(time.Minute)
	wantIDs(t, "started", f.ll.started, "wi_a")
}
