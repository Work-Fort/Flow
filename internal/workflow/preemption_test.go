// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

const (
	preemptedFort = "fort_here"
	savedCommit   = "0123456789abcdef0123456789abcdef01234567"
	laterCommit   = "89abcdef0123456789abcdef0123456789abcdef"
)

// newVMLauncher gives every worker a VM ID of its own, like a real runtime.
type newVMLauncher struct {
	*inspectingLauncher
	vms   atomic.Int64
	crash bool // the next teardown ends Flow
}

func (l *newVMLauncher) TeardownWorker(ctx context.Context, itemID, node string) error {
	if l.crash {
		l.crash = false
		panic("Flow stopped")
	}
	return l.inspectingLauncher.TeardownWorker(ctx, itemID, node)
}

func (l *newVMLauncher) SpawnWorker(ctx context.Context, spec domain.WorkerSpec) (domain.WorkerHandle, error) {
	h, err := l.inspectingLauncher.SpawnWorker(ctx, spec)
	if err != nil {
		return h, err
	}
	h.VMID = fmt.Sprintf("vm-%d", l.vms.Add(1))
	l.set(func() {
		st := l.status[spec.WorkItemID]
		st.VMID = h.VMID
		l.status[spec.WorkItemID] = st
	})
	return h, nil
}

type preemptionFixture struct {
	*workerFixture
	l *newVMLauncher
}

// newPreemptionFixture has a running worker for wi_wk and no chat at all.
func newPreemptionFixture(t *testing.T, store domain.Store) *preemptionFixture {
	t.Helper()
	f := &preemptionFixture{workerFixture: newWorkerFixtureOn(t, store, `{"worker_identity":["flow-dev"]}`, `{"combine_repo":"flow"}`, false),
		l: &newVMLauncher{inspectingLauncher: newInspectingLauncher()}}
	f.restartFlow()
	f.transition(t, "trn_df_start")
	f.wantSpawns(t, 1)
	return f
}

// restartFlow builds the service anew, without what the old one remembered.
func (f *preemptionFixture) restartFlow() {
	f.svc = New(f.store, nil, evaluators.New()).WithForges(f.forges).WithPeerIntake(preemptedFort, nil).
		WithWorkers(f.l, WorkerDefaults{Image: "img"}).WithWorkerLiveness(time.Second, 0)
	f.svc.workers.sync, f.svc.workers.lastLogSettle = true, time.Millisecond
}

func (f *preemptionFixture) wantSpawns(t *testing.T, n int) {
	t.Helper()
	if got := len(f.l.spawns); got != n {
		t.Fatalf("%d worker starts, want %d", got, n)
	}
}

// preempt ends the running worker and returns the runtime's event about it.
func (f *preemptionFixture) preempt(r *domain.CheckpointReceipt) domain.WorkerEvent {
	f.l.kill("wi_wk", 143, "")
	return f.event(r)
}

func (f *preemptionFixture) event(r *domain.CheckpointReceipt) domain.WorkerEvent {
	code := 143
	return domain.WorkerEvent{Type: domain.WorkerEventExited, WorkItemID: "wi_wk", VMName: "worker-wi_wk", VMID: fmt.Sprintf("vm-%d", f.l.vms.Load()),
		Node: "http://n1", ExitCode: &code, Reason: "preempted", FortID: preemptedFort, Checkpoint: r, Timestamp: time.Now()}
}

func pushed(commit string) *domain.CheckpointReceipt {
	return &domain.CheckpointReceipt{Status: "pushed", WorkItemID: "wi_wk", Branch: "wip/wi_wk", CommitSHA: commit, SavedAt: "2027-01-02T10:00:00Z"}
}

// preempted returns the payloads of the item's worker_preempted events.
func (f *preemptionFixture) preempted(t *testing.T) []deathPayload {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkerPreempted)})
	if err != nil {
		t.Fatal(err)
	}
	out := make([]deathPayload, len(evs))
	for i, e := range evs {
		if err := json.Unmarshal(e.Payload, &out[i]); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func (f *preemptionFixture) wantEvents(t *testing.T, want map[domain.AuditEventType]int) {
	t.Helper()
	got := auditTypes(t, f.store, "ins_wk")
	for typ, n := range want {
		if got[typ] != n {
			t.Errorf("%d %s events, want %d", got[typ], typ, n)
		}
	}
}

// wantRecovery checks what the latest worker was told to go on from.
func (f *preemptionFixture) wantRecovery(t *testing.T, branch, commit string) {
	t.Helper()
	env := f.l.spawns[len(f.l.spawns)-1].Env
	if env[EnvRecoveryBranch] != branch || env[EnvRecoveryCommit] != commit {
		t.Errorf("worker env has recovery %q %q, want %q %q", env[EnvRecoveryBranch], env[EnvRecoveryCommit], branch, commit)
	}
	info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	got := domain.RecoveryPoint{}
	if info.Recovery != nil {
		got = *info.Recovery
	}
	if got.Branch != branch || got.CommitSHA != commit {
		t.Errorf("inspect shows recovery %+v, want %q %q", got, branch, commit)
	}
}

func TestPreemptionCheckpoint(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]func(*testing.T, *preemptionFixture){
		"verified push resumes once": func(t *testing.T, f *preemptionFixture) {
			f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(strings.ToUpper(savedCommit))))
			f.wantSpawns(t, 2)
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 1, domain.AuditEventWorkerSpawned: 2,
				domain.AuditEventWorkerExited: 0, domain.AuditEventWorkerReaped: 0, domain.AuditEventWorkerTornDown: 1})
			p := f.preempted(t)[0]
			if p.Checkpoint.Status != domain.CheckpointPushed || p.Checkpoint.CommitSHA != savedCommit || p.Preemptions != 1 {
				t.Errorf("recorded %+v", p.preemption)
			}
			if f.l.spawns[1].KeepWorkspace {
				t.Error("the new worker is tied to the old one's host")
			}
			runs, err := f.store.ListWorkerRuns(ctx, "wi_wk")
			if err != nil || len(runs) != 2 || runs[0].Outcome != domain.WorkerRunPreempted || runs[1].Outcome != domain.WorkerRunRunning {
				t.Errorf("runs = %+v, %v", runs, err)
			}
			if _, err := f.store.GetQueuedSpawn(ctx, "wi_wk"); err == nil {
				t.Error("a start is still stored")
			}
		},
		"unreachable chat does not matter": func(t *testing.T, f *preemptionFixture) {
			f.svc.WithChat(&recordingChat{postErr: func(domain.ChatNotice) error { return domain.ErrRuntimeUnavailable }})
			f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(savedCommit)))
			f.wantSpawns(t, 2)
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
		},
		"duplicate events": func(t *testing.T, f *preemptionFixture) {
			ev := f.preempt(pushed(savedCommit))
			for range 3 {
				f.svc.HandleWorkerEvent(ctx, ev)
			}
			f.restartFlow()
			f.svc.HandleWorkerEvent(ctx, ev)
			f.svc.SweepWorkerLiveness(ctx)
			f.wantSpawns(t, 2)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 1, domain.AuditEventWorkerSpawned: 2, domain.AuditEventWorkerSpawnQueued: 1})
		},
		"event for something else": func(t *testing.T, f *preemptionFixture) {
			for name, change := range map[string]func(*domain.WorkerEvent){
				"fort":           func(ev *domain.WorkerEvent) { ev.FortID = "fort_other" },
				"vm":             func(ev *domain.WorkerEvent) { ev.VMID = "vm-0" },
				"run":            func(ev *domain.WorkerEvent) { ev.RunID = "run_old" },
				"attempt":        func(ev *domain.WorkerEvent) { ev.SpawnAttemptID = "spa_old" },
				"receipt's item": func(ev *domain.WorkerEvent) { ev.Checkpoint.WorkItemID = "wi_other" },
				"item":           func(ev *domain.WorkerEvent) { ev.WorkItemID = "wi_other" },
				"name only":      func(ev *domain.WorkerEvent) { ev.VMID = "" },
			} {
				ev := f.event(pushed(savedCommit))
				change(&ev)
				f.svc.HandleWorkerEvent(ctx, ev)
				if announced, receipt := f.svc.workers.knownPreemption("wi_wk", f.spawnID(t)); announced || receipt != nil {
					t.Errorf("wrong %s: the event was taken for the worker's", name)
				}
			}
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0, domain.AuditEventWorkerExited: 0, domain.AuditEventWorkerTornDown: 0})
			// A crash after them is a crash.
			f.l.kill("wi_wk", 1, "crashed")
			f.svc.SweepWorkerLiveness(ctx)
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0, domain.AuditEventWorkerExited: 1})
		},
		"event that names run and attempt": func(t *testing.T, f *preemptionFixture) {
			ev := f.preempt(pushed(savedCommit))
			ev.VMID, ev.RunID, ev.SpawnAttemptID = "", f.l.spawns[0].RunID, f.l.spawns[0].SpawnAttemptID
			f.svc.HandleWorkerEvent(ctx, ev)
			f.wantSpawns(t, 2)
		},
		"item left the worker step": func(t *testing.T, f *preemptionFixture) {
			ev := f.event(pushed(savedCommit))
			f.transition(t, "trn_df_review")
			f.svc.HandleWorkerEvent(ctx, ev)
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0})
			if it, _ := f.store.GetWorkItem(ctx, "wi_wk"); it.CurrentStepID == "stp_df_in_progress" {
				t.Error("the item moved back")
			}
		},
		"failed push and hard kill keep the earlier point": func(t *testing.T, f *preemptionFixture) {
			failed := &domain.CheckpointReceipt{Status: "failed", WorkItemID: "wi_wk", Branch: "wip/wi_wk", CommitSHA: laterCommit, Reason: "push rejected"}
			f.svc.HandleWorkerEvent(ctx, f.preempt(failed))
			f.wantSpawns(t, 2)
			f.wantRecovery(t, "", "")
			f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(savedCommit)))
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.svc.HandleWorkerEvent(ctx, f.preempt(failed))
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.svc.HandleWorkerEvent(ctx, f.preempt(nil))
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.wantSpawns(t, 5)

			ps := f.preempted(t)
			if c := ps[0].Checkpoint; c.Status != domain.CheckpointFailed || c.Reason != "push rejected" || c.CommitSHA != "" || ps[0].Recovery != nil {
				t.Errorf("failed push recorded as %+v, recovery %+v", c, ps[0].Recovery)
			}
			if c := ps[3].Checkpoint; c.Status != domain.CheckpointUnverified || c.Reason == "" || c.CommitSHA != "" {
				t.Errorf("hard kill recorded as %+v", c)
			}
		},
		"stopped worker stays stopped": func(t *testing.T, f *preemptionFixture) {
			ev := f.event(pushed(savedCommit))
			if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "kaz"); err != nil {
				t.Fatal(err)
			}
			f.svc.HandleWorkerEvent(ctx, ev)
			f.svc.SweepWorkerLiveness(ctx)
			f.restartFlow()
			f.svc.HandleWorkerEvent(ctx, ev)
			f.svc.ReconcileWorkerTeardowns(ctx, true)
			f.svc.retryQueuedSpawns(spawnWake{all: true})
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0, domain.AuditEventWorkerSpawnQueued: 0})
		},
		"stop during the resume wins": func(t *testing.T, f *preemptionFixture) {
			ev := f.preempt(pushed(savedCommit))
			seen, stopped := 0, false // the second look is right before the resume
			f.l.set(func() {
				f.l.afterInspect = func() {
					if seen++; seen == 2 {
						stopped = true
						// What StopItemWorker stores, before its turn on the op queue.
						f.svc.recordAudit(ctx, nil, domain.AuditEvent{Type: domain.AuditEventWorkerStopped, WorkflowID: "ins_wk", AgentID: "kaz",
							Payload: json.RawMessage(`{"work_item_id":"wi_wk"}`)})
					}
				}
			})
			f.svc.HandleWorkerEvent(ctx, ev)
			if !stopped {
				t.Fatal("the worker was not stopped in time to test anything")
			}
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0})
			if _, err := f.store.GetQueuedSpawn(ctx, "wi_wk"); err == nil {
				t.Error("a start is stored for a stopped worker")
			}
		},
		"Flow stops during the resume": func(t *testing.T, f *preemptionFixture) {
			f.l.crash = true
			func() {
				defer func() { _ = recover() }()
				f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(savedCommit)))
			}()
			f.wantSpawns(t, 1)
			f.restartFlow()
			f.svc.SweepWorkerLiveness(ctx)
			f.svc.ReconcileWorkerTeardowns(ctx, true)
			f.svc.retryQueuedSpawns(spawnWake{all: true})
			f.svc.SweepWorkerLiveness(ctx)
			f.wantSpawns(t, 2)
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 1, domain.AuditEventWorkerSpawned: 2})
		},
		"announced before the end": func(t *testing.T, f *preemptionFixture) {
			ev := f.event(nil)
			ev.Type, ev.Reason, ev.ExitCode = domain.WorkerEventPreempted, "", nil
			f.svc.HandleWorkerEvent(ctx, ev) // it still runs
			f.wantSpawns(t, 1)
			end := f.preempt(pushed(savedCommit))
			end.Reason = "exited"
			f.svc.HandleWorkerEvent(ctx, end)
			f.wantSpawns(t, 2)
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
		},
		"only preemptions resume": func(t *testing.T, f *preemptionFixture) {
			f.l.kill("wi_wk", 137, "oom_killed")
			ev := f.event(pushed(savedCommit)) // announced, but it ran out of memory first
			f.svc.HandleWorkerEvent(ctx, ev)
			f.wantSpawns(t, 1)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: 0, domain.AuditEventWorkerExited: 1})
		},
		"storm ends": func(t *testing.T, f *preemptionFixture) {
			chat := &recordingChat{}
			f.svc.WithChat(chat)
			for range maxPreemptionResumes + 3 {
				f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(savedCommit)))
			}
			f.wantSpawns(t, 1+maxPreemptionResumes)
			f.wantEvents(t, map[domain.AuditEventType]int{domain.AuditEventWorkerPreempted: maxPreemptionResumes, domain.AuditEventWorkerExited: 1})
			if msgs := chat.all(); len(msgs) != 1 || !strings.Contains(msgs[0], "6 times in a row") {
				t.Errorf("notices = %q", msgs)
			}
			// A person's restart goes on from the saved work and counts anew.
			if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "kaz"); err != nil {
				t.Fatal(err)
			}
			f.wantRecovery(t, "wip/wi_wk", savedCommit)
			f.svc.HandleWorkerEvent(ctx, f.preempt(nil))
			f.wantSpawns(t, 3+maxPreemptionResumes)
		},
		"rework does not get an old point": func(t *testing.T, f *preemptionFixture) {
			f.svc.HandleWorkerEvent(ctx, f.preempt(pushed(savedCommit)))
			f.transition(t, "trn_df_review")
			if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_wk", TransitionID: "trn_df_review_rework", ActorAgentID: "lead", Reason: "fix it", CallerIDs: []string{"lead"}}); err != nil {
				t.Fatal(err)
			}
			f.wantSpawns(t, 3)
			f.wantRecovery(t, "", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			onBothStores(t, func(t *testing.T, store domain.Store) { test(t, newPreemptionFixture(t, store)) })
		})
	}
}

func (f *preemptionFixture) spawnID(t *testing.T) string {
	t.Helper()
	hist, err := f.svc.workerHistories(context.Background(), "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	return hist["wi_wk"].spawned.ID
}
