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
)

func readItemLogs(svc *Service, opts domain.WorkerLogsOpts) (body, source string, err error) {
	l, err := svc.ItemWorkerLogs(context.Background(), "wi_wk", opts)
	if err != nil {
		return "", "", err
	}
	defer l.Close()
	b, err := io.ReadAll(l)
	return string(b), l.Source, err
}

// wantSaved checks the saved log that both logs and inspect report.
func (f *livenessFixture) wantSaved(t *testing.T, body, ended string) {
	t.Helper()
	l, err := f.svc.ItemWorkerLogs(context.Background(), "wi_wk", domain.WorkerLogsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	b, _ := io.ReadAll(l)
	if string(b) != body || l.Source != WorkerLogSourceSnapshot || l.WorkerEnded != ended || l.SavedAt == nil {
		t.Fatalf("logs = %q, %+v; want %q of a worker that ended %s", b, l, body, ended)
	}
	info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
	if err != nil || info.SavedLog == nil || !info.SavedLog.Available || info.SavedLog.WorkerEnded != ended || info.SavedLog.SavedAt == nil {
		t.Fatalf("inspect = %+v, %v", info, err)
	}
}

// wantNoLog checks that there is no log and that logs and inspect say why.
func (f *livenessFixture) wantNoLog(t *testing.T, reason string) {
	t.Helper()
	if _, _, err := readItemLogs(f.svc, domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrLogsUnavailable) || !strings.Contains(err.Error(), "("+reason+")") {
		t.Fatalf("logs err = %v, want reason %q", err, reason)
	}
	info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
	if err != nil || info.SavedLog == nil || info.SavedLog.Available || info.SavedLog.Error != reason || info.SavedLog.SavedAt != nil {
		t.Fatalf("inspect = %+v, %v", info, err)
	}
}

func TestLastLog_SavedOnEveryNormalRemoval(t *testing.T) {
	ctx := context.Background()
	for name, remove := range map[string]func(*testing.T, *livenessFixture){
		"hand-in": func(t *testing.T, f *livenessFixture) { f.transition(t, "trn_df_review") },
		"stop": func(t *testing.T, f *livenessFixture) {
			if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		},
		"restart, then the new worker does not start": func(t *testing.T, f *livenessFixture) {
			f.l.spawnErr = errors.New("no image")
			if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
			f.transition(t, "trn_df_start")
			f.l.logs["wi_wk"] = "pushed secret-line\n"
			remove(t, f)
			if len(f.l.teardowns) != 1 {
				t.Fatalf("teardowns = %v", f.l.teardowns)
			}
			f.wantSaved(t, "pushed secret-line\n", WorkerEndedNormally)

			// Removing again what is gone keeps the log.
			if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
			f.wantSaved(t, "pushed secret-line\n", WorkerEndedNormally)

			evs, err := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_wk"})
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range evs {
				if strings.Contains(string(e.Payload), "secret-line") {
					t.Errorf("%s event contains the log", e.Type)
				}
			}
			if msgs := strings.Join(f.chat.all(), "\n"); strings.Contains(msgs, "secret-line") {
				t.Errorf("chat contains the log: %s", msgs)
			}
		})
	}
}

func TestLastLog_Bounds(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	var logs strings.Builder
	for i := 1; i <= 3000; i++ {
		fmt.Fprintf(&logs, "line %d\n", i)
	}
	f.l.logs["wi_wk"] = logs.String()
	f.transition(t, "trn_df_review")
	b, _, err := readItemLogs(f.svc, domain.WorkerLogsOpts{})
	if err != nil || !strings.HasPrefix(b, "line 2001\n") || !strings.HasSuffix(b, "line 3000\n") {
		t.Fatalf("log = %d bytes, %v", len(b), err)
	}
	if b, _, _ := readItemLogs(f.svc, domain.WorkerLogsOpts{Tail: 1}); b != "line 3000\n" {
		t.Fatalf("tail 1 = %q", b)
	}
}

// The latest worker's log wins, however it and the earlier ones ended.
func TestLastLog_LatestWorkerWins(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	restart := func() {
		t.Helper()
		if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
			t.Fatal(err)
		}
	}
	crash := func(log string) {
		f.l.logs["wi_wk"] = log
		f.l.kill("wi_wk", 1, "")
		f.svc.SweepWorkerLiveness(ctx)
	}
	f.transition(t, "trn_df_start")
	crash("crash 1\n")
	f.wantSaved(t, "crash 1\n", WorkerEndedCrashed)

	restart() // removes a worker that is gone already
	if _, err := f.store.GetWorkerLog(ctx, "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("restart after a crash saved a log: %v", err)
	}
	f.l.logs["wi_wk"] = "live 2\n"
	if b, source, err := readItemLogs(f.svc, domain.WorkerLogsOpts{}); err != nil || b != "live 2\n" || source != WorkerLogSourceLive {
		t.Fatalf("running: %q, %q, %v", b, source, err)
	}
	if info, err := f.svc.InspectItemWorker(ctx, "wi_wk"); err != nil || info.SavedLog != nil {
		t.Fatalf("running: saved log = %+v, %v", info.SavedLog, err)
	}
	f.l.logs["wi_wk"] = "normal 2\n"
	f.transition(t, "trn_df_review")
	f.wantSaved(t, "normal 2\n", WorkerEndedNormally)

	f.transition(t, "trn_df_gate")
	f.reject(t)
	f.l.logsErr = errors.New("boom") // the new worker's log, not an older one
	if _, _, err := readItemLogs(f.svc, domain.WorkerLogsOpts{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("running without logs: err = %v", err)
	}
	f.l.logsErr = nil
	crash("crash 3\n")
	f.wantSaved(t, "crash 3\n", WorkerEndedCrashed)
	if _, err := f.store.GetWorkerLog(ctx, "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("log of worker 2 still stored: %v", err)
	}

	restart()
	f.l.logs["wi_wk"] = "normal 4\n"
	f.transition(t, "trn_df_review")
	f.wantSaved(t, "normal 4\n", WorkerEndedNormally)
	f.transition(t, "trn_df_gate")
	f.reject(t)
	f.l.logsErr = errors.New("boom")
	f.transition(t, "trn_df_review")
	f.wantNoLog(t, "boom")
}

func TestLastLog_RuntimeWithoutLogs(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.wantNoLog(t, domain.ErrLogsUnavailable.Error())

	f = newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.svc.workers.inspector = nil
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.wantNoLog(t, logReasonUnsupported)
}

// Only the first removal attempt reads the log.
func TestLastLog_FirstAttemptOnly(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.l.teardownErrs = []error{errors.New("busy")}
	f.transition(t, "trn_df_start")
	f.l.logs["wi_wk"] = "first\n"
	f.transition(t, "trn_df_review")
	f.l.logs["wi_wk"] = "second\n"
	f.svc.ReconcileWorkerTeardowns(context.Background(), true)
	if len(f.l.teardowns) != 2 {
		t.Fatalf("teardowns = %v", f.l.teardowns)
	}
	f.wantSaved(t, "first\n", WorkerEndedNormally)
}

// A worker that is gone by the hand-in leaves what its last heartbeat saved.
func TestLastLog_FallsBackToHeartbeat(t *testing.T) {
	f := newWatchFixture(t)
	f.l.logs["wi_wk"] = "compiling\n"
	f.sweepAfter(0)
	f.l.vanish("wi_wk")
	f.transition(t, "trn_df_review")
	f.wantSaved(t, "compiling\n", WorkerEndedNormally)
}

// hangingLogs never answers a log request until ctx ends.
type hangingLogs struct{ *inspectingLauncher }

func (hangingLogs) WorkerLogs(ctx context.Context, _, _ string, _ domain.WorkerLogsOpts) (io.ReadCloser, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestLastLog_SlowRuntime(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	w := f.svc.workers
	w.sync, w.inspector, w.lastLogTimeout = false, hangingLogs{f.l}, 2*time.Second
	start := time.Now()
	f.transition(t, "trn_df_review")
	if d := time.Since(start); d >= w.lastLogTimeout {
		t.Errorf("the hand-in took %s", d)
	}
	f.svc.WaitWorkers()
	if len(f.l.teardowns) != 1 {
		t.Fatalf("teardowns = %v", f.l.teardowns)
	}
	w.inspector = f.l
	f.wantNoLog(t, "the runtime did not return the log within 2s")
}

func TestLastLog_Retention(t *testing.T) {
	f := newLivenessFixture(t, `{"worker_identity":"worker"}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	now := time.Now()
	f.svc.workers.now = func() time.Time { return now }
	f.transition(t, "trn_df_start")
	f.l.logs["wi_wk"] = "done\n"
	f.transition(t, "trn_df_review")

	now = now.Add(30 * 24 * time.Hour)
	f.svc.pruneLastLogs(ctx)
	f.wantSaved(t, "done\n", WorkerEndedNormally) // the item is still open

	if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_wk", TransitionID: "trn_df_review_close", ActorAgentID: "a", CallerIDs: []string{"a"}, Reason: "obsolete"}); err != nil {
		t.Fatal(err)
	}
	now = time.Now().Add(lastLogRetention - time.Minute)
	f.svc.workers.lastLogsPruned = time.Time{}
	f.svc.pruneLastLogs(ctx)
	f.wantSaved(t, "done\n", WorkerEndedNormally)

	now = now.Add(2 * time.Minute)
	f.svc.pruneLastLogs(ctx) // ran a moment ago
	f.wantSaved(t, "done\n", WorkerEndedNormally)
	now = now.Add(lastLogPruneInterval)
	f.svc.pruneLastLogs(ctx)
	if _, _, err := readItemLogs(f.svc, domain.WorkerLogsOpts{}); !errors.Is(err, domain.ErrLogsUnavailable) {
		t.Fatalf("after the retention time: err = %v", err)
	}
}
