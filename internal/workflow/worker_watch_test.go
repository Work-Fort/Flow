// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// watchedLauncher is an inspectingLauncher whose runtime also takes
// heartbeats and has an event stream, like Nexus.
type watchedLauncher struct {
	*inspectingLauncher
	beats   []string // VM names, guarded by mu
	beatErr error
	block   chan struct{} // when set, heartbeats hang until it closes or ctx ends
}

func (l *watchedLauncher) HeartbeatWorker(ctx context.Context, st domain.WorkerStatus) error {
	l.mu.Lock()
	l.beats = append(l.beats, st.VMName)
	block, err := l.block, l.beatErr
	l.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (l *watchedLauncher) WatchWorkerEvents(context.Context, string) (<-chan domain.WorkerEvent, error) {
	return make(chan domain.WorkerEvent), nil
}

func (l *watchedLauncher) beatCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.beats)
}

type watchFixture struct {
	*livenessFixture
	wl  *watchedLauncher
	now time.Time
}

// newWatchFixture starts a worker whose clock the test controls.
func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	f := &watchFixture{livenessFixture: newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`), now: time.Now()}
	f.wl = &watchedLauncher{inspectingLauncher: f.l}
	f.svc = f.newWatchedService()
	f.transition(t, "trn_df_start")
	f.now = time.Now().Add(time.Second) // past the spawn, so no grace applies
	return f
}

func (f *watchFixture) newWatchedService() *Service {
	svc := New(f.store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).WithWorkers(f.wl, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	svc.workers.sync, svc.workers.lastLogSettle = true, time.Millisecond
	svc.workers.now = func() time.Time { return f.now }
	return svc
}

func (f *watchFixture) sweepAfter(d time.Duration) {
	f.now = f.now.Add(d)
	f.svc.SweepWorkerLiveness(context.Background())
}

func (f *watchFixture) reap(reason string) {
	f.svc.HandleWorkerEvent(context.Background(), domain.WorkerEvent{
		Type: domain.WorkerEventReaped, WorkItemID: "wi_wk", VMName: "worker-wi-wk", Node: "https://node-7.example:8377", Reason: reason})
}

func (f *watchFixture) wantNotices(t *testing.T, n int) []string {
	t.Helper()
	msgs := f.chat.all()
	if len(msgs) != n {
		t.Fatalf("notices = %v, want %d", msgs, n)
	}
	return msgs
}

func TestWorkerHeartbeat_IntervalAndRunningOnly(t *testing.T) {
	f := newWatchFixture(t)
	for i, step := range []struct {
		after time.Duration
		want  int
	}{{0, 1}, {30 * time.Second, 1}, {4 * time.Minute, 1}, {30 * time.Second, 2}, {time.Minute, 2}, {4 * time.Minute, 3}} {
		f.sweepAfter(step.after)
		if got := f.wl.beatCount(); got != step.want {
			t.Fatalf("step %d: heartbeats = %d, want %d", i, got, step.want)
		}
	}

	// A VM that is neither running nor dead gets none.
	f.l.mu.Lock()
	st := f.l.status["wi_wk"]
	st.State = "created"
	f.l.status["wi_wk"] = st
	f.l.mu.Unlock()
	f.sweepAfter(time.Hour)
	// Nor does a dead one.
	f.l.kill("wi_wk", 1, "")
	f.sweepAfter(time.Hour)
	if got := f.wl.beatCount(); got != 3 {
		t.Fatalf("heartbeats = %d after the worker stopped running, want 3", got)
	}

	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if strings.Contains(string(e.Type), "heartbeat") {
			t.Fatalf("heartbeat audited: %s", e.Type)
		}
	}
}

func TestWorkerHeartbeat_StopsWhenNotNeeded(t *testing.T) {
	for name, end := range map[string]func(*testing.T, *watchFixture){
		"hand_in": func(t *testing.T, f *watchFixture) { f.transition(t, "trn_df_review") },
		"operator_stop": func(t *testing.T, f *watchFixture) {
			if _, err := f.svc.StopItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWatchFixture(t)
			f.sweepAfter(0)
			f.l.mu.Lock()
			vm := f.l.status["wi_wk"]
			f.l.mu.Unlock()
			end(t, f)
			f.l.mu.Lock()
			f.l.status["wi_wk"] = vm // even if the VM is somehow still running
			f.l.mu.Unlock()
			f.sweepAfter(time.Hour)
			if got := f.wl.beatCount(); got != 1 {
				t.Fatalf("heartbeats = %d, want 1", got)
			}
			if n := len(f.svc.workers.watches); n != 0 {
				t.Fatalf("%d watches left behind", n)
			}
			for _, msg := range f.chat.all() {
				if strings.Contains(msg, "Flow worker for") {
					t.Fatalf("worker failure notice: %q", msg)
				}
			}
		})
	}
}

func TestWorkerHeartbeat_FailureIsHarmless(t *testing.T) {
	for name, err := range map[string]error{"failed": errors.New("boom"), "unsupported": domain.ErrWorkerHeartbeatUnsupported} {
		t.Run(name, func(t *testing.T) {
			f := newWatchFixture(t)
			f.wl.beatErr = err
			f.l.logs["wi_wk"] = "working\n"
			f.sweepAfter(0)
			f.sweepAfter(time.Minute)
			f.sweepAfter(5 * time.Minute)
			if got := f.wl.beatCount(); got != 2 {
				t.Fatalf("heartbeats = %d, want 2", got)
			}
			info, ierr := f.svc.InspectItemWorker(context.Background(), "wi_wk")
			if ierr != nil || info.State != domain.WorkerStateRunning || info.LastEvent != string(domain.AuditEventWorkerSpawned) {
				t.Fatalf("info = %+v, %v", info, ierr)
			}
			f.wantNotices(t, 0)
			// The log tail is saved all the same.
			if tail, _ := f.svc.workers.savedTail("wi_wk", f.svc.workers.watches["wi_wk"].spawnID); tail != "working\n" {
				t.Fatalf("tail = %q", tail)
			}
		})
	}
}

func TestWorkerHeartbeat_SlowNodeDoesNotBlockSweep(t *testing.T) {
	f := newWatchFixture(t)
	f.svc.workers.sync = false
	f.wl.block = make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.sweepAfter(0)
		f.sweepAfter(time.Hour) // the first is still in flight: no second one
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a hanging heartbeat blocked the sweep")
	}
	close(f.wl.block)
	f.svc.WaitWorkers()
	if got := f.wl.beatCount(); got != 1 {
		t.Fatalf("heartbeats = %d, want 1", got)
	}
}

// The reaped event and the sweep can notice a removed worker in either order.
// Both give the same record and one notice.
func TestWorkerReaped_SameResultInEitherOrder(t *testing.T) {
	for name, notice := range map[string]func(*testing.T, *watchFixture){
		"event_before_sweep": func(_ *testing.T, f *watchFixture) {
			f.l.vanish("wi_wk")
			f.reap("idle_timeout")
			f.sweepAfter(30 * time.Second)
		},
		"sweep_before_event": func(t *testing.T, f *watchFixture) {
			f.l.vanish("wi_wk")
			f.sweepAfter(0)
			f.sweepAfter(30 * time.Second)
			f.wantNotices(t, 0)
			f.reap("idle_timeout")
		},
		"event_before_vm_is_gone": func(t *testing.T, f *watchFixture) {
			f.reap("idle_timeout")
			f.wantNotices(t, 0)
			f.l.vanish("wi_wk")
			f.sweepAfter(30 * time.Second)
		},
		"event_while_busy": func(t *testing.T, f *watchFixture) {
			f.l.vanish("wi_wk")
			f.svc.workers.mu.Lock()
			f.svc.workers.tail["wi_wk"] = make(chan struct{})
			f.svc.workers.mu.Unlock()
			f.reap("idle_timeout")
			f.wantNotices(t, 0)
			f.svc.workers.mu.Lock()
			delete(f.svc.workers.tail, "wi_wk")
			f.svc.workers.mu.Unlock()
			f.sweepAfter(30 * time.Second)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWatchFixture(t)
			notice(t, f)
			f.reap("idle_timeout") // a duplicate from another node's stream
			f.sweepAfter(time.Hour)
			p := f.deathPayload(t, domain.AuditEventWorkerReaped)
			if p.ExitReason != "idle_timeout" || p.RuntimeEvent != domain.WorkerEventReaped || p.VMName != "worker-wi-wk" {
				t.Fatalf("payload = %+v", p)
			}
			if msgs := f.wantNotices(t, 1); !strings.Contains(msgs[0], "reason: idle_timeout") {
				t.Fatalf("notice = %q", msgs[0])
			}
		})
	}
}

func TestWorkerReaped_EventNeverArrives(t *testing.T) {
	f := newWatchFixture(t)
	f.l.vanish("wi_wk")
	f.sweepAfter(0)
	f.sweepAfter(workerReasonWait - time.Second)
	f.wantNotices(t, 0)
	f.sweepAfter(time.Second)
	if msgs := f.wantNotices(t, 1); !strings.Contains(msgs[0], "disappeared") || strings.Contains(msgs[0], "reason:") {
		t.Fatalf("notice = %q", msgs[0])
	}
	if p := f.deathPayload(t, domain.AuditEventWorkerReaped); p.ExitReason != "" || p.RuntimeEvent != "" {
		t.Fatalf("payload = %+v", p)
	}
	f.reap("idle_timeout") // far too late
	f.sweepAfter(time.Hour)
	f.wantNotices(t, 1)
}

// After a Flow restart the driver cannot map a VM to its work item yet, so
// the event is matched by the VM recorded at the spawn.
func TestWorkerReaped_UnattributedAndStaleEvents(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	hist, err := f.svc.workerHistories(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	vmName, vmID := spawnedVM(hist["wi_wk"].spawned)
	if vmName == "" || vmID == "" {
		t.Fatalf("spawn event names no vm: %q %q", vmName, vmID)
	}
	f.l.vanish("wi_wk")
	// An event about an earlier VM of the item says nothing about this one.
	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventReaped, WorkItemID: "wi_wk", VMName: vmName, VMID: "vm_old", Reason: "stopped_ttl"})
	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventReaped, VMName: "worker-other", VMID: "vm_other", Reason: "stopped_ttl"})
	f.wantNotices(t, 0)

	f.svc.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventReaped, VMName: vmName, VMID: vmID, Reason: "max_duration"})
	if msgs := f.wantNotices(t, 1); !strings.Contains(msgs[0], "reason: max_duration") {
		t.Fatalf("notice = %q", msgs[0])
	}
}

func TestWorkerReaped_UsesSavedLogTail(t *testing.T) {
	f := newWatchFixture(t)
	var logs strings.Builder
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&logs, "line %d %s\n", i, strings.Repeat("x", 200))
	}
	f.l.logs["wi_wk"] = logs.String()
	f.sweepAfter(0)
	savedAt := f.now.UTC()
	f.l.vanish("wi_wk")
	f.sweepAfter(2 * time.Minute)
	f.reap("killed on node-7")

	p := f.deathPayload(t, domain.AuditEventWorkerReaped)
	if len(p.LogTail) == 0 || len(p.LogTail) > crashLogMaxBytes || !strings.Contains(p.LogTail, "line 1000 ") || p.LogError != "" {
		t.Fatalf("log tail: %d bytes, error %q", len(p.LogTail), p.LogError)
	}
	if p.LogSavedAt == nil || !p.LogSavedAt.Equal(savedAt) {
		t.Fatalf("saved at %v, want %v", p.LogSavedAt, savedAt)
	}
	msg := f.wantNotices(t, 1)[0]
	if !strings.Contains(msg, "flow items worker logs wi_wk") || !strings.Contains(msg, "last saved "+savedAt.Format(time.RFC3339)) {
		t.Fatalf("notice = %q", msg)
	}
	if strings.Contains(msg, "line 1000") || strings.Contains(msg, "node-7") {
		t.Fatalf("notice leaks log lines or a node name: %q", msg)
	}

	ctx := context.Background()
	saved, err := f.svc.ItemWorkerLogs(ctx, "wi_wk", domain.WorkerLogsOpts{Tail: 1})
	if err != nil || saved.Source != WorkerLogSourceSnapshot || saved.WorkerEnded != WorkerEndedCrashed || saved.SavedAt == nil || !saved.SavedAt.Equal(savedAt) {
		t.Fatalf("logs = %+v, %v", saved, err)
	}
	if b, _ := io.ReadAll(saved); !strings.HasPrefix(string(b), "line 1000 ") {
		t.Fatalf("body = %q", b)
	}
	info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
	if err != nil || !info.CrashLogAvailable || info.CrashLogSavedAt == nil || !info.CrashLogSavedAt.Equal(savedAt) {
		t.Fatalf("info = %+v, %v", info, err)
	}

	// A new worker does not inherit the old one's tail.
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	f.l.vanish("wi_wk")
	f.reap("idle_timeout")
	if p := f.deathPayload(t, domain.AuditEventWorkerReaped); p.LogTail != "" || p.LogError != logReasonNotFound {
		t.Fatalf("second worker: log tail %q, error %q", p.LogTail, p.LogError)
	}
}

func TestChatReason(t *testing.T) {
	for _, c := range []struct{ reason, node, want string }{
		{"idle_timeout", "https://node-7.example:8377", "idle_timeout"},
		{"lost https://node-7.example:8377", "https://node-7.example:8377", "lost (node)"},
		{"Node-7 and node-7.example died", "https://node-7.example:8377", "(node) and (node) died"},
		{"exit 127 on 127.0.0.1", "http://127.0.0.1:8377", "exit 127 on (node)"},
		{"local error", "local", "local error"},
	} {
		if got := chatReason(c.reason, c.node); got != c.want {
			t.Errorf("chatReason(%q, %q) = %q, want %q", c.reason, c.node, got, c.want)
		}
	}
}
