// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// inspectingLauncher is a fakeLauncher that also tracks worker state, like a
// runtime that implements domain.WorkerInspector.
type inspectingLauncher struct {
	*fakeLauncher
	mu      sync.Mutex
	status  map[string]domain.WorkerStatus
	logs    map[string]string
	logsErr error // returned by WorkerLogs for existing workers

	stops   int
	graces  []time.Duration
	stopErr error                                              // returned by StopWorker
	onStop  func(ctx context.Context)                          // runs at the first stop, after the state change
	readLog func(itemID string) (body io.Reader, handled bool) // replaces the log, if set; runs with mu held

	inspectErr   error  // returned by InspectWorker
	afterInspect func() // runs after each inspection, with mu held
}

func newInspectingLauncher() *inspectingLauncher {
	return &inspectingLauncher{fakeLauncher: &fakeLauncher{}, status: map[string]domain.WorkerStatus{}, logs: map[string]string{}}
}

func (l *inspectingLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	h, err := l.fakeLauncher.SpawnWorker(ctx, spec)
	if err == nil {
		l.mu.Lock()
		l.status[spec.WorkItemID] = domain.WorkerStatus{WorkItemID: spec.WorkItemID, VMName: h.VMName, VMID: h.VMID, Node: h.Node, State: domain.WorkerStateRunning}
		l.mu.Unlock()
	}
	return h, err
}

func (l *inspectingLauncher) TeardownWorker(ctx context.Context, itemID, node string) error {
	err := l.fakeLauncher.TeardownWorker(ctx, itemID, node)
	if err == nil {
		l.mu.Lock()
		delete(l.status, itemID)
		delete(l.logs, itemID)
		l.mu.Unlock()
	}
	return err
}

// ReleaseWorker is recorded like a teardown of "keep:<item>".
func (l *inspectingLauncher) ReleaseWorker(ctx context.Context, itemID, node string) error {
	err := l.fakeLauncher.TeardownWorker(ctx, "keep:"+itemID, node)
	if err == nil {
		l.vanish(itemID)
	}
	return err
}

func (l *inspectingLauncher) InspectWorker(_ context.Context, itemID, _ string) (domain.WorkerStatus, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.afterInspect != nil {
		defer l.afterInspect()
	}
	if l.inspectErr != nil {
		return domain.WorkerStatus{}, l.inspectErr
	}
	st, ok := l.status[itemID]
	if !ok {
		return domain.WorkerStatus{}, domain.ErrNotFound
	}
	return st, nil
}

func (l *inspectingLauncher) WorkerLogs(_ context.Context, itemID, _ string, _ domain.WorkerLogsOpts) (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.status[itemID]; !ok {
		return nil, domain.ErrNotFound
	}
	if l.logsErr != nil {
		return nil, l.logsErr
	}
	if l.readLog != nil {
		if body, ok := l.readLog(itemID); ok {
			return io.NopCloser(body), nil
		}
	}
	logs, ok := l.logs[itemID]
	if !ok {
		return nil, domain.ErrLogsUnavailable
	}
	return io.NopCloser(strings.NewReader(logs)), nil
}

func (l *inspectingLauncher) StopWorker(ctx context.Context, itemID, _ string, grace time.Duration) error {
	l.mu.Lock()
	l.graces = append(l.graces, grace)
	l.stops++
	st, ok := l.status[itemID]
	if ok && l.stopErr == nil && st.State == domain.WorkerStateRunning {
		code := 143
		st.State, st.LastExitCode = domain.WorkerStateStopped, &code
		l.status[itemID] = st
	}
	onStop, err := l.onStop, l.stopErr
	l.onStop = nil
	l.mu.Unlock()
	if !ok {
		return domain.ErrNotFound
	}
	if onStop != nil {
		onStop(ctx)
	}
	if err == nil {
		err = ctx.Err()
	}
	return err
}

func (l *inspectingLauncher) set(change func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change()
}

func (l *inspectingLauncher) kill(itemID string, code int, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	st := l.status[itemID]
	st.State, st.LastExitCode, st.ExitReason = domain.WorkerStateStopped, &code, reason
	l.status[itemID] = st
}

func (l *inspectingLauncher) vanish(itemID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.status, itemID)
}

type recordingChat struct {
	mu      sync.Mutex
	msgs    []string // "<channel>: <content>"
	notices []domain.ChatNotice
	keys    map[string]bool
	// unknown handles come back unresolved; postErr, when set, decides the
	// outcome of a notice before it is delivered.
	unknown []string
	postErr func(domain.ChatNotice) error
}

func (c *recordingChat) PostNotice(_ context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.postErr != nil {
		if err := c.postErr(n); err != nil {
			return nil, err
		}
	}
	res := &domain.ChatNoticeResult{}
	for _, m := range n.Mentions {
		if slices.Contains(c.unknown, m) {
			res.UnresolvedMentions = append(res.UnresolvedMentions, m)
		}
	}
	if n.IdempotencyKey != "" {
		if c.keys[n.IdempotencyKey] {
			return res, nil
		}
		if c.keys == nil {
			c.keys = map[string]bool{}
		}
		c.keys[n.IdempotencyKey] = true
	}
	c.msgs = append(c.msgs, n.Channel+": "+n.Content)
	c.notices = append(c.notices, n)
	res.MessageID = int64(len(c.notices))
	return res, nil
}

func (c *recordingChat) PostMessage(_ context.Context, channel, content string, _ json.RawMessage) (int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, channel+": "+content)
	return int64(len(c.msgs)), nil
}
func (c *recordingChat) CreateChannel(context.Context, string, bool) error { return nil }
func (c *recordingChat) JoinChannel(context.Context, string) error         { return nil }

func (c *recordingChat) all() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.msgs...)
}

type livenessFixture struct {
	*workerFixture
	l    *inspectingLauncher
	chat *recordingChat
}

func newLivenessFixture(t *testing.T, runtimeCfg, fields string) *livenessFixture {
	t.Helper()
	f := newWorkerFixture(t, runtimeCfg, fields, false)
	lf := &livenessFixture{workerFixture: f, l: newInspectingLauncher(), chat: &recordingChat{}}
	lf.svc = lf.newService()
	return lf
}

// newService builds a service on the fixture's store, as after a restart.
func (f *livenessFixture) newService() *Service {
	svc := New(f.store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).WithWorkers(f.l, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	svc.workers.sync, svc.workers.lastLogSettle = true, time.Millisecond
	return svc
}

func (f *livenessFixture) deathPayload(t *testing.T, typ domain.AuditEventType) deathPayload {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(typ)})
	if err != nil || len(evs) == 0 {
		t.Fatalf("no %s event (err=%v)", typ, err)
	}
	var p deathPayload
	if err := json.Unmarshal(evs[len(evs)-1].Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestWorkerLiveness_ExitSnapshotsCleansUpAndNotifiesOnce(t *testing.T) {
	f := newLivenessFixture(t, `{"node_url":"http://n1"}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")

	f.svc.SweepWorkerLiveness(ctx) // running: nothing to do
	if msgs := f.chat.all(); len(msgs) != 0 {
		t.Fatalf("running worker produced notices: %v", msgs)
	}

	var logs strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&logs, "line %d\n", i)
	}
	f.l.logs["wi_wk"] = logs.String()
	f.l.kill("wi_wk", 137, "oom")
	f.svc.SweepWorkerLiveness(ctx)

	p := f.deathPayload(t, domain.AuditEventWorkerExited)
	if p.ExitCode == nil || *p.ExitCode != 137 || p.ExitReason != "oom" || p.NotifyChannel != "flow" {
		t.Fatalf("payload = %+v", p)
	}
	if !strings.HasPrefix(p.LogTail, "line 101\n") || !strings.HasSuffix(p.LogTail, "line 300\n") {
		t.Fatalf("log tail not bounded to the last 200 lines: %q...", p.LogTail[:20])
	}
	if got := f.l.teardowns; len(got) != 1 || got[0] != "wi_wk@http://n1" {
		t.Fatalf("teardowns = %v", got)
	}
	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], "flow: ") || !strings.Contains(msgs[0], "wi_wk (X) exited (exit code 137, reason: oom)") ||
		!strings.Contains(msgs[0], "flow items worker logs wi_wk") || !strings.Contains(msgs[0], "flow items worker restart wi_wk") {
		t.Fatalf("notices = %v", msgs)
	}

	// Repeat sweeps, a restarted daemon and a late runtime event stay quiet.
	f.svc.SweepWorkerLiveness(ctx)
	restarted := f.newService()
	restarted.SweepWorkerLiveness(ctx)
	restarted.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventExited, WorkItemID: "wi_wk"})
	if msgs := f.chat.all(); len(msgs) != 1 {
		t.Fatalf("notice repeated: %v", msgs)
	}

	// The crash log outlives the VM.
	b, source, err := readItemLogs(restarted, domain.WorkerLogsOpts{Tail: 2})
	if err != nil || source != WorkerLogSourceSnapshot {
		t.Fatalf("logs = %q, %v", source, err)
	}
	if string(b) != "line 299\nline 300\n" {
		t.Fatalf("snapshot tail = %q", b)
	}
	info, err := restarted.InspectItemWorker(ctx, "wi_wk")
	if err != nil || info.State != "exited" || !info.CrashLogAvailable || info.LastExitCode == nil || *info.LastExitCode != 137 || !info.InWorkerSteps {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestWorkerLiveness_ReapedWorkerKeepsRuntimeReason(t *testing.T) {
	f := newLivenessFixture(t, `{"notify_channel":"#ops"}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	f.l.vanish("wi_wk")

	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventReaped, WorkItemID: "wi_wk", VMName: "worker-wi-wk", Reason: "idle_timeout"})
	p := f.deathPayload(t, domain.AuditEventWorkerReaped)
	if p.ExitReason != "idle_timeout" || p.RuntimeEvent != "reaped" || p.LogTail != "" {
		t.Fatalf("payload = %+v", p)
	}
	if got := f.l.teardowns; len(got) != 1 {
		t.Fatalf("orphaned clones not swept: teardowns = %v", got)
	}
	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.HasPrefix(msgs[0], "ops: ") || !strings.Contains(msgs[0], "disappeared") || !strings.Contains(msgs[0], "idle_timeout") {
		t.Fatalf("notices = %v", msgs)
	}
	f.svc.SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 1 {
		t.Fatalf("reap notified twice: %v", f.chat.all())
	}
}

func TestWorkerLiveness_SpawnGraceAndUnattributedEvents(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.svc.WithWorkerLiveness(time.Second, time.Hour)
	f.svc.workers.watcher = silentWatcher{} // like Nexus
	f.transition(t, "trn_df_start")
	f.l.kill("wi_wk", 1, "")

	f.svc.SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 0 {
		t.Fatal("sweep acted inside the spawn grace window")
	}
	// A runtime event is evidence enough; one without a work item triggers
	// a sweep, which still honours the grace window.
	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventExited, VMName: "worker-unknown"})
	if len(f.chat.all()) != 0 {
		t.Fatal("unattributed event bypassed the grace window")
	}
	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventExited, WorkItemID: "wi_wk"})
	if msgs := f.chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], "exit code 1") {
		t.Fatalf("notices = %v", msgs)
	}
}

// silentWatcher is the event source of a runtime that has one.
type silentWatcher struct{}

func (silentWatcher) WatchWorkerEvents(context.Context, string) (<-chan domain.WorkerEvent, error) {
	return nil, nil
}

// Without runtime events, only the sweep can notice an early exit.
func TestWorkerLiveness_EarlyExitWithoutEvents(t *testing.T) {
	code := 1
	for name, tc := range map[string]struct {
		status  *domain.WorkerStatus // nil: missing
		err     error
		notices int
	}{
		"exited":              {status: &domain.WorkerStatus{State: domain.WorkerStateExited, LastExitCode: &code}, notices: 1},
		"exited without code": {status: &domain.WorkerStatus{State: domain.WorkerStateExited}},
		"missing":             {},
		"created":             {status: &domain.WorkerStatus{State: "created"}},
		"starting":            {status: &domain.WorkerStatus{State: "starting"}},
		"running":             {status: &domain.WorkerStatus{State: domain.WorkerStateRunning}},
		"inspect error":       {status: &domain.WorkerStatus{State: domain.WorkerStateExited, LastExitCode: &code}, err: errors.New("engine down")},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
			f.svc.WithWorkerLiveness(time.Second, time.Hour)
			f.transition(t, "trn_df_start")
			f.l.vanish("wi_wk")
			if tc.status != nil {
				f.l.status["wi_wk"] = *tc.status
			}
			f.l.inspectErr = tc.err
			for range 2 {
				f.svc.SweepWorkerLiveness(context.Background())
			}
			if msgs := f.chat.all(); len(msgs) != tc.notices || len(f.l.teardowns) != tc.notices {
				t.Errorf("notices = %v, teardowns = %v; want %d of each", msgs, f.l.teardowns, tc.notices)
			}
		})
	}
}

// A worker that is removed between the sweep and the handling of its exit is
// missing, so the grace applies again.
func TestWorkerLiveness_EarlyExitRemovedMeanwhile(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.svc.WithWorkerLiveness(time.Second, time.Hour)
	f.transition(t, "trn_df_start")
	f.l.kill("wi_wk", 1, "")
	f.l.afterInspect = func() { delete(f.l.status, "wi_wk") }
	f.svc.SweepWorkerLiveness(ctx)
	if msgs := f.chat.all(); len(msgs) != 0 {
		t.Fatalf("notices during the grace = %v", msgs)
	}
	f.svc.WithWorkerLiveness(time.Second, 0)
	f.svc.SweepWorkerLiveness(ctx)
	if msgs := f.chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], "disappeared") {
		t.Fatalf("notices after the grace = %v", msgs)
	}
}

func TestWorkerLiveness_SkipsBusyAndPendingTeardown(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	f.l.kill("wi_wk", 1, "")
	if err := f.store.PutWorkerTeardown(ctx, &domain.WorkerTeardown{WorkItemID: "wi_wk", InstanceID: "ins_wk", Token: "t", NextRetryAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.svc.SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 0 {
		t.Fatal("sweep acted on an item with a pending teardown")
	}
	if err := f.store.DeleteWorkerTeardown(ctx, "wi_wk", "t"); err != nil {
		t.Fatal(err)
	}
	f.svc.workers.mu.Lock()
	f.svc.workers.tail["wi_wk"] = make(chan struct{})
	f.svc.workers.mu.Unlock()
	f.svc.SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 0 {
		t.Fatal("sweep acted on a busy item")
	}
}

func TestWorkerStop_SuppressesSilentDeathNotices(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")

	res, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice")
	if err != nil || res.Action != "stop" {
		t.Fatalf("stop = %+v, %v", res, err)
	}
	if len(f.l.teardowns) != 1 {
		t.Fatalf("teardowns = %v", f.l.teardowns)
	}
	f.svc.SweepWorkerLiveness(ctx)
	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventReaped, WorkItemID: "wi_wk"})
	if msgs := f.chat.all(); len(msgs) != 0 {
		t.Fatalf("operator stop produced notices: %v", msgs)
	}
	item, _ := f.store.GetWorkItem(ctx, "wi_wk")
	if item.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("stop moved the item to %s", item.CurrentStepID)
	}
	info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
	if err != nil || info.State != "stopped" || !info.OperatorStopped {
		t.Fatalf("info = %+v, %v", info, err)
	}
}

func TestWorkerStop_ShowsWhoAndWhen(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := &livenessFixture{workerFixture: newWorkerFixtureOn(t, store, `{}`, `{"combine_repo":"flow"}`, false), l: newInspectingLauncher(), chat: &recordingChat{}}
		f.svc = f.newService()
		ctx := context.Background()
		// views returns the worker as inspect and as list show it.
		views := func() []WorkerInfo {
			t.Helper()
			info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
			if err != nil {
				t.Fatal(err)
			}
			list, err := f.svc.ListWorkers(ctx, ListWorkersFilter{InstanceID: "ins_wk"})
			if err != nil || len(list) != 1 {
				t.Fatalf("list = %+v, %v", list, err)
			}
			return append(list, *info)
		}
		wantNotStopped := func(when string) {
			t.Helper()
			for _, w := range views() {
				b, err := json.Marshal(w)
				if err != nil {
					t.Fatal(err)
				}
				if w.OperatorStopped || strings.Contains(string(b), `"stopped_by"`) || strings.Contains(string(b), `"stopped_at"`) {
					t.Fatalf("%s: %s", when, b)
				}
			}
		}
		stop := func(actor string) {
			t.Helper()
			if _, err := f.svc.StopItemWorker(ctx, "wi_wk", actor); err != nil {
				t.Fatal(err)
			}
			evs, err := store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkerStopped)})
			if err != nil || len(evs) == 0 {
				t.Fatalf("events = %v, %v", evs, err)
			}
			at := evs[len(evs)-1].OccurredAt
			for _, w := range views() {
				if !w.OperatorStopped || w.StoppedBy != actor || w.StoppedAt == nil || !w.StoppedAt.Equal(at) {
					t.Fatalf("stopped by %s at %s: %+v", actor, at, w)
				}
			}
		}

		f.transition(t, "trn_df_start")
		wantNotStopped("running")
		stop("alice")
		time.Sleep(2 * time.Millisecond) // the stores order events by time
		stop("voidable-lead")            // the latest stop counts
		if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
			t.Fatal(err)
		}
		wantNotStopped("started again")
		f.l.kill("wi_wk", 3, "")
		f.svc.SweepWorkerLiveness(ctx)
		wantNotStopped("crashed")
	})
}

func TestWorkerRestart_StartsNewGeneration(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	f.l.kill("wi_wk", 2, "")
	f.svc.SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 1 {
		t.Fatalf("notices = %v", f.chat.all())
	}

	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if len(f.l.spawns) != 2 {
		t.Fatalf("spawns = %d, want 2", len(f.l.spawns))
	}
	info, _ := f.svc.InspectItemWorker(ctx, "wi_wk")
	if info.State != domain.WorkerStateRunning || info.OperatorStopped {
		t.Fatalf("after restart: %+v", info)
	}
	// The new generation is watched (and notified) afresh.
	f.l.kill("wi_wk", 3, "")
	f.svc.SweepWorkerLiveness(ctx)
	if msgs := f.chat.all(); len(msgs) != 2 || !strings.Contains(msgs[1], "exit code 3") {
		t.Fatalf("notices = %v", msgs)
	}

	// Restart clears an operator stop too.
	if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if info, _ := f.svc.InspectItemWorker(ctx, "wi_wk"); info.State != domain.WorkerStateRunning || info.OperatorStopped {
		t.Fatalf("after stop+restart: %+v", info)
	}

	// If a restart after a worker death fails to spawn, report spawn_failed
	// rather than keeping the previous generation's exited state.
	f.l.kill("wi_wk", 4, "oom")
	f.svc.SweepWorkerLiveness(ctx)
	f.l.spawnErr = errors.New("quota exceeded")
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if info, _ := f.svc.InspectItemWorker(ctx, "wi_wk"); info.State != "spawn_failed" || info.LastSpawnError == "" {
		t.Fatalf("after dead+failed restart: %+v", info)
	}
	f.l.spawnErr = nil

	f.transition(t, "trn_df_review")
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("restart outside worker steps: err = %v, want ErrInvalidState", err)
	}
}

func TestWorkerControl_Validation(t *testing.T) {
	f := newLivenessFixture(t, "", `{}`)
	ctx := context.Background()
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "a"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("no runtime config: err = %v", err)
	}
	if _, err := f.svc.StopItemWorker(ctx, "wi_nope", "a"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing item: err = %v", err)
	}
	g := newWorkerFixture(t, `{}`, `{}`, false)
	noWorkers := New(g.store, nil, evaluators.New())
	if _, err := noWorkers.StopItemWorker(ctx, "wi_wk", "a"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("no launcher: err = %v", err)
	}
}

func TestWorkerSpawnFailure_NotifiesOncePerAttempt(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.l.spawnErr = errors.New("nexus http 403: vm quota exceeded")
	f.transition(t, "trn_df_start")

	msgs := f.chat.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0], "failed to start: nexus http 403: vm quota exceeded") {
		t.Fatalf("notices = %v", msgs)
	}
	f.svc.SweepWorkerLiveness(ctx)
	f.newService().SweepWorkerLiveness(ctx)
	if len(f.chat.all()) != 1 {
		t.Fatalf("spawn failure re-notified: %v", f.chat.all())
	}
	info, _ := f.svc.InspectItemWorker(ctx, "wi_wk")
	if info.State != "spawn_failed" || !strings.Contains(info.LastSpawnError, "quota") {
		t.Fatalf("info = %+v", info)
	}

	f.l.spawnErr = nil
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	if info, _ := f.svc.InspectItemWorker(ctx, "wi_wk"); info.State != domain.WorkerStateRunning {
		t.Fatalf("after restart: %+v", info)
	}
}

func TestWorkerNotifyChannel_Resolution(t *testing.T) {
	ctx := context.Background()
	f := newLivenessFixture(t, `{}`, `{}`)
	if err := f.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "voc"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "scope", ChannelName: "#scope", VocabularyID: "voc"}); err != nil {
		t.Fatal(err)
	}
	item := &domain.WorkItem{ID: "wi_1", Fields: json.RawMessage(`{"combine_repo":"org/flow.git"}`)}
	inst := &domain.WorkflowInstance{ID: "ins_1"}
	cases := []struct {
		name string
		item string
		cfg  runtimeInstanceConfig
		inst *domain.WorkflowInstance
		want string
	}{
		{"project_fallback", `{}`, runtimeInstanceConfig{}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1"}, "scope"},
		{"combine_repo_over_project", `{}`, runtimeInstanceConfig{}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1", IntegrationConfigs: []domain.IntegrationConfig{
			{AdapterType: "combine", Config: json.RawMessage(`{"repo":"hive"}`)}}}, "hive"},
		{"item_repo_over_project", `{"combine_repo":"org/flow.git"}`, runtimeInstanceConfig{}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1"}, "flow"},
		{"runtime_repo_over_project", `{}`, runtimeInstanceConfig{Repo: "adjutant"}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1"}, "adjutant"},
		{"chat", `{"combine_repo":"flow"}`, runtimeInstanceConfig{}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1", IntegrationConfigs: []domain.IntegrationConfig{
			{AdapterType: "combine", Config: json.RawMessage(`{"repo":"hive"}`)},
			{AdapterType: "chat", Config: json.RawMessage(`{"channel":"#chatcfg"}`)}}}, "chatcfg"},
		{"runtime", `{"combine_repo":"flow"}`, runtimeInstanceConfig{NotifyChannel: "rt"}, &domain.WorkflowInstance{ID: "i", ProjectID: "prj_1"}, "rt"},
		{"item", `{"notify_channel":"#mine"}`, runtimeInstanceConfig{NotifyChannel: "rt"}, inst, "mine"},
	}
	for _, c := range cases {
		item.Fields = json.RawMessage(c.item)
		if got := f.svc.workerNotifyChannel(ctx, c.inst, c.cfg, item); got != c.want {
			t.Errorf("%s: channel = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestListWorkers_FiltersAndMergesState(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()

	if got, err := f.svc.ListWorkers(ctx, ListWorkersFilter{}); err != nil || len(got) != 0 {
		t.Fatalf("before start: %v, %v", got, err)
	}
	f.transition(t, "trn_df_start")
	got, err := f.svc.ListWorkers(ctx, ListWorkersFilter{})
	if err != nil || len(got) != 1 {
		t.Fatalf("list = %v, %v", got, err)
	}
	w := got[0]
	if w.WorkItemID != "wi_wk" || w.State != domain.WorkerStateRunning || w.Live == nil || w.StepKey != "in_progress" || w.SpawnedAt == nil {
		t.Fatalf("worker = %+v", w)
	}
	if got, _ := f.svc.ListWorkers(ctx, ListWorkersFilter{Allow: func(*domain.WorkflowInstance) bool { return false }}); len(got) != 0 {
		t.Fatalf("Allow not applied: %v", got)
	}
	if _, err := f.svc.ListWorkers(ctx, ListWorkersFilter{InstanceID: "ins_nope"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown instance: err = %v", err)
	}
	f.l.vanish("wi_wk")
	if got, _ := f.svc.ListWorkers(ctx, ListWorkersFilter{InstanceID: "ins_wk"}); len(got) != 1 || got[0].State != domain.WorkerStateMissing {
		t.Fatalf("vanished worker = %+v", got)
	}
}

func TestItemWorkerLogs_LiveAndUnavailable(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	if _, err := f.svc.ItemWorkerLogs(ctx, "wi_wk", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrLogsUnavailable) {
		t.Fatalf("no logs: err = %v", err)
	}
	f.l.logs["wi_wk"] = "hello\n"
	b, source, err := readItemLogs(f.svc, domain.WorkerLogsOpts{})
	if err != nil || source != WorkerLogSourceLive {
		t.Fatalf("logs = %q, %v", source, err)
	}
	if string(b) != "hello\n" {
		t.Fatalf("logs = %q", b)
	}
	if _, err := f.svc.ItemWorkerLogs(ctx, "wi_nope", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing item: err = %v", err)
	}
}

func TestWorkerLiveness_RecordsWhyLogsAreMissing(t *testing.T) {
	ptr := func(s string) *string { return &s }
	cases := []struct {
		name    string
		logs    *string // nil: the runtime cannot serve logs
		logsErr error
		vanish  bool
		reason  string // "" means the log was saved
	}{
		{name: "unavailable", reason: domain.ErrLogsUnavailable.Error()},
		{name: "not_found", logsErr: domain.ErrNotFound, reason: logReasonNotFound},
		{name: "vm_gone", vanish: true, reason: logReasonNotFound},
		{name: "fetch_failed", logsErr: errors.New("boom"), reason: "boom"},
		{name: "empty_body", logs: ptr(""), reason: logReasonEmpty},
		{name: "blank_body", logs: ptr("\n\n"), reason: logReasonEmpty},
		{name: "normal", logs: ptr("panic: lost\n")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
			ctx := context.Background()
			f.transition(t, "trn_df_start")
			typ := domain.AuditEventWorkerExited
			if c.logs != nil {
				f.l.logs["wi_wk"] = *c.logs
			}
			f.l.logsErr = c.logsErr
			f.l.kill("wi_wk", 1, "")
			if c.vanish {
				typ = domain.AuditEventWorkerReaped
				f.l.vanish("wi_wk")
			}
			f.svc.SweepWorkerLiveness(ctx)
			f.l.logsErr = nil

			p := f.deathPayload(t, typ)
			if p.LogError != c.reason || (p.LogTail != "") != (c.reason == "") {
				t.Fatalf("log_error = %q, log_tail = %q", p.LogError, p.LogTail)
			}
			info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
			if err != nil || info.CrashLogError != c.reason || info.CrashLogAvailable != (c.reason == "") {
				t.Fatalf("info = %+v, %v", info, err)
			}
			msgs := f.chat.all()
			if len(msgs) != 1 {
				t.Fatalf("notices = %v", msgs)
			}
			none := strings.Contains(msgs[0], "no logs were returned by the server")
			cmd := strings.Contains(msgs[0], "flow items worker logs")
			if none != (c.reason != "") || cmd != (c.reason == "") {
				t.Fatalf("notice = %q", msgs[0])
			}
			_, source, err := readItemLogs(f.svc, domain.WorkerLogsOpts{})
			if c.reason == "" {
				if err != nil || source != WorkerLogSourceSnapshot {
					t.Fatalf("logs = %q, %v", source, err)
				}
			} else if !errors.Is(err, domain.ErrLogsUnavailable) || !strings.Contains(err.Error(), "("+c.reason+")") {
				t.Fatalf("logs err = %v, want reason %q", err, c.reason)
			}
		})
	}
}

// An empty live log means "no output yet" for a running worker, but for a
// dead one still awaiting teardown Flow answers with what it recorded.
func TestItemWorkerLogs_EmptyLiveLog(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	f.transition(t, "trn_df_start")
	f.l.logs["wi_wk"] = ""
	b, source, err := readItemLogs(f.svc, domain.WorkerLogsOpts{})
	if err != nil || source != WorkerLogSourceLive {
		t.Fatalf("running: logs = %q, %v", source, err)
	}
	if len(b) != 0 {
		t.Fatalf("running: body = %q", b)
	}

	f.l.kill("wi_wk", 1, "")
	dead := f.l.status["wi_wk"]
	f.svc.SweepWorkerLiveness(ctx)
	f.l.status["wi_wk"], f.l.logs["wi_wk"] = dead, "" // the VM is still there
	if _, err := f.svc.ItemWorkerLogs(ctx, "wi_wk", domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrLogsUnavailable) || !strings.Contains(err.Error(), logReasonEmpty) {
		t.Fatalf("dead: err = %v", err)
	}
}

func TestBoundTail(t *testing.T) {
	if got := boundTail([]byte("a\x00b\xff\n"), 2, 1<<10); got != "ab\uFFFD\n" {
		t.Fatalf("invalid text = %q", got)
	}
	big := strings.Repeat("x", 100) + "\n" + strings.Repeat("y", 10) + "\n"
	if got := boundTail([]byte(big), 200, 50); got != strings.Repeat("y", 10)+"\n" {
		t.Fatalf("byte bound = %q", got)
	}
	if got := boundTail([]byte("a\nb\nc\n"), 2, 1<<10); got != "b\nc\n" {
		t.Fatalf("line bound = %q", got)
	}
}
