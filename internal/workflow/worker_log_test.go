// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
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

// What a worker prints while it is being stopped is in its saved log, and
// trouble with the stop or the log neither loses the earlier log nor keeps the
// worker.
func TestLastLog_AroundTheStop(t *testing.T) {
	const early, full = "working\n", "working\nfinal summary\n"
	for _, tc := range []struct {
		name  string
		setup func(f *livenessFixture)
		want  string
	}{
		{"printed on stop", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) { f.l.set(func() { f.l.logs["wi_wk"] = full }) }
		}, full},
		{"printed on stop, arrives late", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) {
				reads := 0
				f.l.set(func() {
					f.l.readLog = func(string) (io.Reader, bool) {
						reads++
						return strings.NewReader(full[:min(len(early)+6*(reads-1), len(full))]), true
					}
				})
			}
		}, full},
		{"nothing printed on stop", func(*livenessFixture) {}, early},
		{"stop fails", func(f *livenessFixture) { f.l.stopErr = errors.New("no answer") }, early},
		{"stop fails after it took effect", func(f *livenessFixture) {
			f.l.stopErr = errors.New("no answer")
			f.l.onStop = func(context.Context) { f.l.set(func() { f.l.logs["wi_wk"] = full }) }
		}, full},
		{"stop times out", func(f *livenessFixture) {
			f.svc.workers.stopTimeout = func(time.Duration) time.Duration { return 20 * time.Millisecond }
			f.l.onStop = func(ctx context.Context) { <-ctx.Done() }
		}, early},
		{"log unreadable after the stop", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) { f.l.set(func() { f.l.logsErr = errors.New("boom") }) }
		}, early},
		{"log empty after the stop", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) { f.l.set(func() { f.l.logs["wi_wk"] = "" }) }
		}, early},
		{"log breaks off after the stop", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) {
				f.l.set(func() {
					f.l.readLog = func(string) (io.Reader, bool) {
						return io.MultiReader(strings.NewReader("wor"), iotest.ErrReader(errors.New("reset"))), true
					}
				})
			}
		}, early},
		{"one failed read after the stop", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) {
				reads := 0
				f.l.set(func() {
					f.l.logs["wi_wk"] = full
					f.l.readLog = func(string) (io.Reader, bool) {
						reads++
						return iotest.ErrReader(errors.New("reset")), reads == 1
					}
				})
			}
		}, full},
		{"worker removed while it stops", func(f *livenessFixture) {
			f.l.onStop = func(context.Context) { f.l.vanish("wi_wk") }
		}, early},
		{"log never settles", func(f *livenessFixture) {
			f.svc.workers.lastLogTimeout = 100 * time.Millisecond
			f.l.onStop = func(context.Context) {
				reads := 0
				f.l.set(func() {
					f.l.readLog = func(string) (io.Reader, bool) {
						reads++
						return strings.NewReader(full + strings.Repeat("\n", reads)), true
					}
				})
			}
		}, ""},
	} {
		for _, keep := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, keep workspace %v", tc.name, keep), func(t *testing.T) {
				f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
				ctx := context.Background()
				f.transition(t, "trn_df_start")
				f.l.logs["wi_wk"] = early
				tc.setup(f)
				removed := "wi_wk@http://n1"
				if keep {
					removed = "keep:wi_wk@http://n1"
					item, inst, _, _, _, err := f.svc.itemWorkerContext(ctx, "wi_wk")
					if err != nil {
						t.Fatal(err)
					}
					if err := f.svc.attemptTeardown(ctx, inst, f.svc.putTeardown(ctx, item, "", true), ""); err != nil {
						t.Fatal(err)
					}
				} else {
					f.transition(t, "trn_df_review")
				}
				if f.l.stops != 1 || len(f.l.teardowns) != 1 || f.l.teardowns[0] != removed {
					t.Fatalf("stops = %d, teardowns = %v; want one %s", f.l.stops, f.l.teardowns, removed)
				}
				if tc.want != "" {
					f.wantSaved(t, tc.want, WorkerEndedNormally)
				} else if b, _, err := readItemLogs(f.svc, domain.WorkerLogsOpts{}); err != nil || !strings.HasPrefix(b, full) {
					t.Fatalf("logs = %q, %v", b, err)
				}
			})
		}
	}
}

// Flow restarts between the stop and the removal. The item is still in its
// worker step, so only the teardown on record tells the stop from a crash.
func TestLastLog_RestartBetweenStopAndRemoval(t *testing.T) {
	f := newWatchFixture(t)
	ctx := context.Background()
	f.l.logs["wi_wk"] = "working\n"
	item, inst, _, _, _, err := f.svc.itemWorkerContext(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	f.l.onStop = func(context.Context) {
		stopped = true
		f.l.set(func() { f.l.logs["wi_wk"] = "working\nsummary\n" })
		restarted := f.newWatchedService()
		code := 143
		restarted.HandleWorkerEvent(ctx, domain.WorkerEvent{Type: domain.WorkerEventExited, WorkItemID: "wi_wk", VMName: "worker-wi_wk", VMID: "vm-1", ExitCode: &code})
		restarted.SweepWorkerLiveness(ctx)
		if len(f.l.teardowns) != 0 {
			t.Errorf("the stop was handled as a crash: teardowns = %v", f.l.teardowns)
		}
		restarted.ReconcileWorkerTeardowns(ctx, true) // removes the worker
		f.wantSaved(t, "working\nsummary\n", WorkerEndedNormally)
	}
	f.svc.queueTeardown(inst, item, "", domain.WorkerRunEnd{}) // its removal finds nothing left

	if !stopped || f.l.stops != 2 {
		t.Fatalf("stops = %d", f.l.stops)
	}
	f.wantSaved(t, "working\nsummary\n", WorkerEndedNormally)
	f.sweepAfter(time.Hour)
	for _, typ := range []domain.AuditEventType{domain.AuditEventWorkerExited, domain.AuditEventWorkerReaped} {
		if evs, err := f.store.ListAuditEventsFiltered(ctx, domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(typ)}); err != nil || len(evs) != 0 {
			t.Errorf("%s events = %v, %v", typ, evs, err)
		}
	}
	if len(f.l.spawns) != 1 {
		t.Errorf("spawns = %d, want 1", len(f.l.spawns))
	}
	f.wantNotices(t, 0)
}

// A crashed worker is not stopped again, and a retried removal leaves the stop
// to the runtime.
func TestLastLog_StopsOnce(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	f.l.kill("wi_wk", 1, "")
	f.svc.SweepWorkerLiveness(context.Background())
	if f.l.stops != 0 || len(f.l.teardowns) != 1 {
		t.Fatalf("crash: stops = %d, teardowns = %v", f.l.stops, f.l.teardowns)
	}

	f = newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.l.teardownErrs = []error{errors.New("busy")}
	f.transition(t, "trn_df_start")
	f.transition(t, "trn_df_review")
	f.svc.ReconcileWorkerTeardowns(context.Background(), true)
	if f.l.stops != 1 || len(f.l.teardowns) != 2 {
		t.Fatalf("retry: stops = %d, teardowns = %v", f.l.stops, f.l.teardowns)
	}
}
