// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// limitedLauncher refuses to start more than limit workers on its only node.
type limitedLauncher struct {
	*inspectingLauncher
	limit    int
	attempts []string
	started  []string
	fail     map[string]error // by work item, checked before the limit
}

func (l *limitedLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.inspectingLauncher.mu.Lock()
	l.attempts = append(l.attempts, spec.WorkItemID)
	n, err := len(l.status), l.fail[spec.WorkItemID]
	if err == nil && n >= l.limit {
		err = &domain.WorkerCapacityError{Nodes: []string{"http://n1"},
			Err: fmt.Errorf("create worker vm: nexus http 403: vm count quota exceeded (%d > %d): %w", n+1, l.limit, domain.ErrWorkerCapacity)}
	}
	if err == nil {
		l.started = append(l.started, spec.WorkItemID)
	}
	l.inspectingLauncher.mu.Unlock()
	if err != nil {
		return domain.WorkerHandle{}, err
	}
	return l.inspectingLauncher.SpawnWorker(ctx, spec)
}

type queueFixture struct {
	*livenessFixture
	ll    *limitedLauncher
	clock time.Time
}

// newQueueFixture has room for one worker, and wi_wk already uses it.
func newQueueFixture(t *testing.T, async bool) *queueFixture {
	t.Helper()
	lf := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f := &queueFixture{livenessFixture: lf, clock: time.Now(),
		ll: &limitedLauncher{inspectingLauncher: lf.l, limit: 1, fail: map[string]error{}}}
	f.restartFlow(async)
	f.transition(t, "trn_df_start")
	f.svc.WaitWorkers()
	f.ll.attempts, f.ll.started = nil, nil
	return f
}

// restartFlow replaces the service, keeping the store and the runtime.
func (f *queueFixture) restartFlow(async bool) {
	f.svc = New(f.store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).WithWorkers(f.ll, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	f.svc.workers.sync, f.svc.workers.lastLogSettle = !async, time.Millisecond
	if !async { // the fake clock is not safe for concurrent use
		f.svc.workers.now = func() time.Time { return f.clock }
	}
}

func (f *queueFixture) move(t *testing.T, id, transition string) {
	t.Helper()
	if _, err := f.svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: id, TransitionID: transition, ActorAgentID: "a"}); err != nil {
		t.Fatalf("%s %s: %v", transition, id, err)
	}
}

// start creates an item and moves it into the worker step.
func (f *queueFixture) start(t *testing.T, id string, p domain.Priority) {
	t.Helper()
	f.clock = f.clock.Add(time.Second) // distinct queue times
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: "T " + id,
		CurrentStepID: "stp_df_triage", Priority: p, Fields: withBranch(t, `{"combine_repo":"flow"}`)}); err != nil {
		t.Fatal(err)
	}
	f.move(t, id, "trn_df_start")
}

func (f *queueFixture) info(t *testing.T, id string) *WorkerInfo {
	t.Helper()
	info, err := f.svc.InspectItemWorker(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func (f *queueFixture) queued(t *testing.T) []string {
	t.Helper()
	view, err := f.svc.orderedSpawnQueue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, q := range view.queue {
		ids = append(ids, q.WorkItemID)
	}
	return ids
}

func wantIDs(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func TestSpawnQueue_StartsWhenSlotFrees(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)

	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaiting || info.SpawnQueue == nil || info.SpawnQueue.Attempts != 1 ||
		!strings.Contains(info.SpawnQueue.LastError, "quota") || info.LastSpawnError != "" {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}
	list, err := f.svc.ListWorkers(context.Background(), ListWorkersFilter{})
	if err != nil || !slices.ContainsFunc(list, func(w WorkerInfo) bool { return w.WorkItemID == "wi_a" && w.State == WorkerStateWaiting }) {
		t.Fatalf("list = %+v, %v", list, err)
	}

	f.move(t, "wi_wk", "trn_df_review")
	if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning || info.SpawnQueue != nil {
		t.Fatalf("after the slot freed: %+v", info)
	}
	wantIDs(t, "queue", f.queued(t))
	types := auditTypes(t, f.store, "ins_wk")
	if types[domain.AuditEventWorkerSpawnQueued] != 1 || types[domain.AuditEventWorkerSpawnFailed] != 0 || types[domain.AuditEventWorkerSpawned] != 2 {
		t.Fatalf("audits = %v", types)
	}
}

func TestSpawnQueue_DeadWorkerFreesSlot(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.l.kill("wi_wk", 1, "oom")
	f.svc.SweepWorkerLiveness(context.Background())
	wantIDs(t, "started", f.ll.started, "wi_a")
}

func TestSpawnQueue_Order(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_low", domain.PriorityLow)
	f.start(t, "wi_normal", domain.PriorityNormal)
	f.start(t, "wi_high1", domain.PriorityHigh)
	f.start(t, "wi_high2", domain.PriorityHigh)
	f.start(t, "wi_crit", domain.PriorityCritical)
	want := []string{"wi_crit", "wi_high1", "wi_high2", "wi_low", "wi_normal"}
	wantIDs(t, "queue", f.queued(t), want...)

	// One slot passes from worker to worker.
	f.move(t, "wi_wk", "trn_df_review")
	for i, id := range want {
		wantIDs(t, "started", f.ll.started, want[:i+1]...)
		f.move(t, id, "trn_df_review")
	}
}

func TestSpawnQueue_NewStartDoesNotOvertake(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.ll.limit = 2 // a slot is free, but wi_a has not been retried yet
	f.start(t, "wi_b", domain.PriorityNormal)
	wantIDs(t, "started", f.ll.started, "wi_a")
	wantIDs(t, "queue", f.queued(t), "wi_b")
	f.ll.limit = 10
	f.start(t, "wi_c", domain.PriorityNormal)
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_b", "wi_c")
}

func TestSpawnQueue_TimerBacksOff(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.start(t, "wi_b", domain.PriorityNormal) // forces a second attempt for wi_a
	q, err := f.store.GetQueuedSpawn(context.Background(), "wi_a")
	if err != nil || q.Attempts != 2 || !q.NextRetryAt.Equal(f.clock.UTC().Add(time.Minute)) {
		t.Fatalf("record = %+v, %v", q, err)
	}

	f.ll.attempts = nil
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "attempts before the retry time", f.ll.attempts)
	for _, wait := range []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		f.ll.attempts = nil
		f.clock = f.clock.Add(wait - time.Second)
		f.svc.retryQueuedSpawns(spawnWake{})
		f.clock = f.clock.Add(time.Second)
		f.svc.retryQueuedSpawns(spawnWake{})
		// wi_b waits behind wi_a, without an attempt of its own.
		wantIDs(t, fmt.Sprintf("attempts after %s", wait), f.ll.attempts, "wi_a")
	}

	f.ll.limit = 10 // e.g. the operator raised the limit
	f.clock = f.clock.Add(5 * time.Minute)
	f.svc.retryQueuedSpawns(spawnWake{})
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_b")
}

func TestSpawnQueue_SurvivesRestart(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.start(t, "wi_b", domain.PriorityHigh)
	f.l.vanish("wi_wk") // the slot frees while Flow is down
	f.restartFlow(true)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.svc.RunWorkerReconciler(ctx, time.Hour); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); f.info(t, "wi_b").State != domain.WorkerStateRunning; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("queued worker not started after the restart")
		}
	}
	cancel()
	<-done
	f.svc.WaitWorkers()
	wantIDs(t, "started", f.ll.started, "wi_b")
	wantIDs(t, "queue", f.queued(t), "wi_a")
	if msgs := f.chat.all(); len(msgs) != 2 {
		t.Fatalf("notices = %v, want one per waiting item", msgs)
	}
}

func TestSpawnQueue_DroppedWhenNotWanted(t *testing.T) {
	ctx := context.Background()
	for name, leave := range map[string]func(*testing.T, *queueFixture){
		"item moves on": func(t *testing.T, f *queueFixture) { f.move(t, "wi_a", "trn_df_review") },
		"operator stop": func(t *testing.T, f *queueFixture) {
			if _, err := f.svc.StopItemWorker(ctx, "wi_a", "alice"); err != nil {
				t.Fatal(err)
			}
			if info := f.info(t, "wi_a"); info.State != "stopped" {
				t.Fatalf("state = %s, want stopped", info.State)
			}
		},
		// Changed without a worker hook: noticed on the next attempt.
		"step changed underneath": func(t *testing.T, f *queueFixture) {
			item, err := f.store.GetWorkItem(ctx, "wi_a")
			if err != nil {
				t.Fatal(err)
			}
			item.CurrentStepID = "stp_df_done"
			if err := f.store.UpdateWorkItem(ctx, item); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newQueueFixture(t, false)
			f.start(t, "wi_a", domain.PriorityNormal)
			leave(t, f)
			f.move(t, "wi_wk", "trn_df_review")
			wantIDs(t, "started", f.ll.started)
			wantIDs(t, "queue", f.queued(t))
		})
	}
}

// stopMidSpawn stops the item while its first attempt is being refused.
type stopMidSpawn struct {
	*limitedLauncher
	stop func()
}

func (l *stopMidSpawn) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	l.stop()
	return l.limitedLauncher.SpawnWorker(ctx, spec)
}

func TestSpawnQueue_StopDuringAttemptWins(t *testing.T) {
	f := newQueueFixture(t, true)
	l := &stopMidSpawn{limitedLauncher: f.ll}
	l.stop = func() {
		if _, err := f.svc.StopItemWorker(context.Background(), "wi_a", "alice"); err != nil {
			t.Error(err)
		}
	}
	f.svc.workers.launcher = l
	f.start(t, "wi_a", domain.PriorityNormal)
	f.svc.WaitWorkers()
	wantIDs(t, "queue", f.queued(t))
}

func TestSpawnQueue_PermanentErrorIsNotRetried(t *testing.T) {
	f := newQueueFixture(t, false)
	denied := errors.New("create worker vm: nexus http 403: image not permitted")
	f.ll.fail["wi_a"] = denied
	f.start(t, "wi_a", domain.PriorityNormal)
	if info := f.info(t, "wi_a"); info.State != "spawn_failed" || info.SpawnQueue != nil {
		t.Fatalf("info = %+v", info)
	}
	wantIDs(t, "queue", f.queued(t))

	// One that shows up on a retry ends the wait, and the next item goes on.
	f.start(t, "wi_b", domain.PriorityNormal)
	f.start(t, "wi_c", domain.PriorityNormal)
	f.ll.fail["wi_b"] = denied
	f.ll.attempts = nil
	f.move(t, "wi_wk", "trn_df_review")
	f.clock = f.clock.Add(time.Hour)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	wantIDs(t, "attempts", f.ll.attempts, "wi_b", "wi_c")
	if info := f.info(t, "wi_b"); info.State != "spawn_failed" {
		t.Fatalf("wi_b = %+v", info)
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnFailed]; n != 2 {
		t.Fatalf("worker_spawn_failed audits = %d, want 2", n)
	}
}

func TestSpawnQueue_KeepsPlaceWhileNodeIsUnreachable(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.ll.fail["wi_a"] = fmt.Errorf("connection refused: %w", domain.ErrRuntimeUnavailable)
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaiting || info.SpawnQueue.Attempts != 2 {
		t.Fatalf("info = %+v", info)
	}
	delete(f.ll.fail, "wi_a")
	f.move(t, "wi_wk", "trn_df_review")
	wantIDs(t, "started", f.ll.started, "wi_a")
}

func TestSpawnQueue_NotifiesOnce(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	f.start(t, "wi_b", domain.PriorityNormal) // queued behind wi_a
	for range 5 {
		f.clock = f.clock.Add(time.Hour)
		f.svc.retryQueuedSpawns(spawnWake{})
	}
	f.restartFlow(false)
	f.svc.retryQueuedSpawns(spawnWake{all: true})

	msgs := f.chat.all()
	if len(msgs) != 2 {
		t.Fatalf("notices = %v, want one per item", msgs)
	}
	for i, id := range []string{"wi_a", "wi_b"} {
		if !strings.HasPrefix(msgs[i], "flow: ") || !strings.Contains(msgs[i], id) || !strings.Contains(msgs[i], "waiting for a free worker slot") || strings.Contains(msgs[i], "http://n1") {
			t.Errorf("notice = %q", msgs[i])
		}
	}
	if n := auditTypes(t, f.store, "ins_wk")[domain.AuditEventWorkerSpawnQueued]; n != 2 {
		t.Fatalf("worker_spawn_queued audits = %d, want 2", n)
	}
}

// After a restart nothing starts until Hive was asked for its pauses. That is not
// a hold: the start keeps its wait, whose notice is not repeated.
func TestSpawnQueue_NoticeNotRepeatedWhilePausesAreRead(t *testing.T) {
	f := newQueueFixture(t, false)
	f.start(t, "wi_a", domain.PriorityNormal)
	before, err := f.store.GetQueuedSpawn(t.Context(), "wi_a")
	if err != nil || !before.Notified {
		t.Fatalf("queued start = %+v, %v; want it announced", before, err)
	}

	f.restartFlow(false)
	f.svc.WithFleetPause(&fakePauses{}).PrepareFleetPause(t.Context())
	f.ll.attempts = nil
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	during, err := f.store.GetQueuedSpawn(t.Context(), "wi_a")
	if err != nil || during.WaitingFor != before.WaitingFor || during.LastError != before.LastError || !during.Notified {
		t.Errorf("while the pauses are read: %+v, %v; want %+v", during, err, before)
	}
	wantIDs(t, "attempts while the pauses are read", f.ll.attempts)

	f.svc.firstPauseRead()
	wantIDs(t, "attempts after the read", f.ll.attempts, "wi_a")
	if msgs := f.chat.all(); len(msgs) != 1 {
		t.Errorf("notices = %q, want one", msgs)
	}
}

// Nodes do not hold each other up.
func TestSpawnQueue_FullNodeDoesNotBlockOthers(t *testing.T) {
	f := newQueueFixture(t, false)
	ctx := context.Background()
	f.start(t, "wi_a", domain.PriorityNormal) // waits on n1
	f.start(t, "wi_b", domain.PriorityNormal)
	q, err := f.store.GetQueuedSpawn(ctx, "wi_b")
	if err != nil {
		t.Fatal(err)
	}
	q.Nodes = []string{"http://n2"}
	if err := f.store.UpdateQueuedSpawn(ctx, q); err != nil {
		t.Fatal(err)
	}
	f.ll.attempts = nil
	f.svc.retryQueuedSpawns(wakeNodes([]string{"http://n2/"}))
	wantIDs(t, "attempts", f.ll.attempts, "wi_b")
}

func TestSpawnQueue_ConcurrentStartsNeverExceedLimitOrGetLost(t *testing.T) {
	f := newQueueFixture(t, true)
	var ids []string
	for i := range 8 {
		ids = append(ids, fmt.Sprintf("wi_%d", i))
		f.start(t, ids[i], domain.PriorityNormal)
	}
	f.move(t, "wi_wk", "trn_df_review")
	for range ids {
		f.svc.WaitWorkers()
		// Covers a slot freed just before its waiter was stored.
		f.svc.retryQueuedSpawns(spawnWake{all: true})
		f.svc.WaitWorkers()
		for _, id := range ids {
			if item, _ := f.store.GetWorkItem(context.Background(), id); item.CurrentStepID == "stp_df_in_progress" && f.info(t, id).State == domain.WorkerStateRunning {
				f.move(t, id, "trn_df_review")
				break
			}
		}
	}
	f.svc.WaitWorkers()
	if slices.Sort(f.ll.started); !slices.Equal(f.ll.started, ids) {
		t.Fatalf("started = %v, want each of %v once", f.ll.started, ids)
	}
	msgs := slices.DeleteFunc(f.chat.all(), func(m string) bool { return !strings.Contains(m, "waiting for a free worker slot") })
	if len(msgs) > len(ids) {
		t.Fatalf("%d notices for %d items: %v", len(msgs), len(ids), msgs)
	}
}
