// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// runRecords returns the item's stored runs.
func (f *livenessFixture) runRecords(t *testing.T, want int) []*domain.WorkerRun {
	t.Helper()
	runs, err := f.store.ListWorkerRuns(context.Background(), "wi_wk")
	if err != nil || len(runs) != want {
		t.Fatalf("runs = %+v, %v; want %d", runs, err, want)
	}
	return runs
}

// startedRunIDs returns the FLOW_WORKER_RUN_ID of each try to start a worker.
func (f *livenessFixture) startedRunIDs(t *testing.T, want int) []string {
	t.Helper()
	var ids []string
	for _, sp := range f.l.spawns {
		id := sp.Env[EnvWorkerRunID]
		if !strings.HasPrefix(id, "run_") || id != sp.RunID {
			t.Fatalf("%s = %q, spec has %q", EnvWorkerRunID, id, sp.RunID)
		}
		ids = append(ids, id)
	}
	if len(ids) != want {
		t.Fatalf("starts = %v, want %d", ids, want)
	}
	return ids
}

func (f *livenessFixture) moveInstance(t *testing.T, team, project string) {
	t.Helper()
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	inst.Move = &domain.InstanceMove{FromTeamID: inst.TeamID, FromProjectID: inst.ProjectID, TeamID: team, ProjectID: project}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
}

func (f *livenessFixture) addProjects(t *testing.T, ids ...string) {
	t.Helper()
	ctx := context.Background()
	if err := f.store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Key: "voc", Name: "voc"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if err := f.store.CreateProject(ctx, &domain.Project{ID: id, Name: id, ChannelName: "#" + id, VocabularyID: "voc"}); err != nil {
			t.Fatal(err)
		}
	}
}

// The ID is stored before the worker starts, and is the same in the worker's env,
// its run and its worker_spawned event.
func TestWorkerRunID_AllocatedBeforeStart(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		f.addProjects(t, "prj_1")
		f.moveInstance(t, "own", "prj_1") // named by its slug
		f.svc.WithTeamDirectory(teamOf("agt_1"))
		var during *domain.QueuedSpawn
		f.svc.workers.launcher = &hookLauncher{inspectingLauncher: f.l, before: func() { during = f.startRecord(t) }}
		f.transition(t, "trn_df_start")

		id := f.startedRunIDs(t, 1)[0]
		if during == nil || during.RunID != id {
			t.Fatalf("record during the start = %+v, want run %s", during, id)
		}
		r := f.runRecords(t, 1)[0]
		if r.ID != id || r.ProjectID != "prj_1" || r.TeamID != "tm_own" || r.SpawnedAt.IsZero() {
			t.Errorf("run = %+v, want %s of prj_1 and tm_own", r, id)
		}
		if p := f.spawnedPayloads(t); len(p) != 1 || p[0]["worker_run_id"] != id {
			t.Errorf("worker_spawned = %v, want run %s", p, id)
		}
	})
}

func TestWorkerRunID_NewForEachAttempt(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		restart := func() {
			t.Helper()
			if _, err := f.svc.RestartItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		}
		f.transition(t, "trn_df_start")
		f.transition(t, "trn_df_review")
		f.transition(t, "trn_df_gate")
		f.reject(t) // rework
		restart()
		f.l.kill("wi_wk", 1, "oom")
		f.svc.SweepWorkerLiveness(context.Background())
		restart() // after a crash

		seen := map[string]bool{}
		runs := f.runRecords(t, 4)
		for i, id := range f.startedRunIDs(t, 4) {
			if seen[id] || runs[i].ID != id {
				t.Errorf("start %d has run %s, stored %s; seen before: %v", i, id, runs[i].ID, seen[id])
			}
			seen[id] = true
		}
	})
}

// A start that got no answer, or no slot, is the same run when it is tried again.
func TestWorkerRunID_RetryKeepsID(t *testing.T) {
	for name, err := range map[string]error{
		"no slot":      &domain.WorkerCapacityError{Nodes: []string{"http://n1"}, Err: domain.ErrWorkerCapacity},
		"runtime down": domain.ErrRuntimeUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := runsFixture(t, store)
				f.l.spawnErr = err
				f.transition(t, "trn_df_start")
				f.runRecords(t, 0)
				f.svc = f.newService() // Flow restarts while it waits
				f.svc.retryQueuedSpawns(spawnWake{all: true})
				f.l.spawnErr = nil
				f.svc.retryQueuedSpawns(spawnWake{all: true})

				ids := f.startedRunIDs(t, 3)
				if ids[0] != ids[1] || ids[1] != ids[2] {
					t.Errorf("run IDs = %v, want one", ids)
				}
				if r := f.runRecords(t, 1)[0]; r.ID != ids[0] {
					t.Errorf("run = %s, want %s", r.ID, ids[0])
				}
			})
		})
	}
}

func TestWorkerRunID_LostStartAnswerKeepsID(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f, l := newBootedFixture(t, store)
		l.loseAnswers, l.booted = 1, func(string) {}
		f.transition(t, "trn_df_start")
		f.svc.retryQueuedSpawns(spawnWake{all: true}) // finds it running
		id := f.startedRunIDs(t, 1)[0]
		if r := f.runRecords(t, 1)[0]; r.ID != id || r.VMID != "vm-1" {
			t.Errorf("run = %+v, want %s on vm-1", r, id)
		}
	})
}

// Flow stopped during a start: the resumed start, or the worker it adopts, has
// the ID that was stored before.
func TestWorkerRunID_ResumedAfterRestart(t *testing.T) {
	const id = "run_stored"
	for name, tc := range map[string]struct {
		running bool
		stored  string // run already stored for the running worker
		want    string
	}{
		"no worker":                    {want: id},
		"worker running":               {running: true, want: id},
		"worker running, run stored":   {running: true, stored: id, want: id},
		"worker running, another's ID": {running: true, stored: "ae_old", want: "ae_old"},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				ctx, at := context.Background(), time.Now().Add(-time.Second)
				f := runsFixture(t, store)
				f.setStep(t, "stp_df_in_progress")
				if err := store.PutQueuedSpawn(ctx, &domain.QueuedSpawn{WorkItemID: "wi_wk", InstanceID: "ins_wk",
					WaitingFor: domain.SpawnWaitStart, Token: "old-process", RunID: id, QueuedAt: at, NextRetryAt: at}); err != nil {
					t.Fatal(err)
				}
				if tc.running {
					f.l.set(func() {
						f.l.status["wi_wk"] = domain.WorkerStatus{WorkItemID: "wi_wk", VMID: "vm-1", State: domain.WorkerStateRunning}
					})
				}
				if tc.stored != "" {
					if err := store.AddWorkerRun(ctx, &domain.WorkerRun{ID: tc.stored, WorkItemID: "wi_wk", InstanceID: "ins_wk", VMID: "vm-1", SpawnedAt: at}); err != nil {
						t.Fatal(err)
					}
				}
				f.svc = f.newService()
				startupPass(f.svc)

				if got := f.l.spawns[0].Env[EnvWorkerRunID]; got != id {
					t.Errorf("%s = %q, want %q", EnvWorkerRunID, got, id)
				}
				if r := f.runRecords(t, 1)[0]; r.ID != tc.want || r.EndedAt != nil {
					t.Errorf("run = %+v, want %s, running", r, tc.want)
				}
				if p := f.spawnedPayloads(t); len(p) != 1 || p[0]["worker_run_id"] != tc.want {
					t.Errorf("worker_spawned = %v, want run %s", p, tc.want)
				}
			})
		})
	}
}

// A start stored by an older version gets an ID, which is stored before the try.
func TestWorkerRunID_StartOfOlderVersion(t *testing.T) {
	f := newStartFixture(t)
	f.leaveStart(t, time.Now().Add(-time.Second))
	f.svc = f.newService()
	var during *domain.QueuedSpawn
	f.svc.workers.launcher = &hookLauncher{inspectingLauncher: f.l, before: func() { during = f.startRecord(t) }}
	startupPass(f.svc)
	if id := f.startedRunIDs(t, 1)[0]; during == nil || during.RunID != id || f.runRecords(t, 1)[0].ID != id {
		t.Errorf("record during the start = %+v, want run %s", during, id)
	}
}

func TestWorkerRunID_MoveKeepsEarlierAttribution(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		f.addProjects(t, "prj_1", "prj_2")
		f.moveInstance(t, "team_1", "prj_1")
		f.transition(t, "trn_df_start")
		f.moveInstance(t, "team_2", "prj_2")
		if _, err := f.svc.RestartItemWorker(context.Background(), "wi_wk", "alice"); err != nil {
			t.Fatal(err)
		}
		runs := f.runRecords(t, 2)
		if runs[0].ProjectID != "prj_1" || runs[0].TeamID != "team_1" || runs[0].Outcome != domain.WorkerRunStopped {
			t.Errorf("run from before the move = %+v", runs[0])
		}
		if runs[1].ProjectID != "prj_2" || runs[1].TeamID != "team_2" {
			t.Errorf("run from after the move = %+v", runs[1])
		}
	})
}

// A worker starts without Hive; its run then has the team as the instance has it.
func TestWorkerRunID_TeamWithoutHive(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.svc.WithTeamDirectory(&fakeTeams{err: errors.New("down")})
	f.transition(t, "trn_df_start")
	if r := f.runRecords(t, 1)[0]; r.TeamID != "team_1" {
		t.Errorf("team = %q, want team_1", r.TeamID)
	}
}

// Config cannot choose the ID.
func TestWorkerRunID_OverConfig(t *testing.T) {
	f := newLivenessFixture(t, `{"env":{"FLOW_WORKER_RUN_ID":"run_forged"}}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	if id := f.startedRunIDs(t, 1)[0]; id == "run_forged" || f.runRecords(t, 1)[0].ID != id {
		t.Errorf("run = %s", id)
	}
}

// Local workers get the ID too, whether they use an account from Hive or one of
// Flow's own providers.
func TestWorkerRunID_LocalMode(t *testing.T) {
	check := func(t *testing.T, f *queueFixture) {
		t.Helper()
		sp := f.spec(t, "wi_a")
		runs, err := f.store.ListWorkerRuns(context.Background(), "wi_a")
		if err != nil || len(runs) != 1 || runs[0].ID == "" || sp.Env[EnvWorkerRunID] != runs[0].ID || runs[0].TeamID != "team_1" {
			t.Errorf("runs = %+v, %v; worker has %q", runs, err, sp.Env[EnvWorkerRunID])
		}
	}
	t.Run("account", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, chatGPT("openai-chatgpt"))
		f.tokens["openai-chatgpt"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		f.wantRunning(t, "wi_a", "openai-chatgpt")
		check(t, f.queueFixture)
	})
	t.Run("own provider", func(t *testing.T) {
		f := newProviderFixture(t, `{}`)
		f.addProvider(t, domain.AgentProviderAnthropic, "own")
		f.startWith(t, "wi_a", "", `{}`)
		check(t, f)
	})
	if !agentEnvAllowed(EnvWorkerRunID) {
		t.Errorf("%s is filtered from the env of local agents", EnvWorkerRunID)
	}
	if agentEnvAllowed("FLOW_WORK_ITEM_ID") || agentEnvAllowed("FLOW_INSTANCE_ID") {
		t.Error("the work item variables of workers are no longer filtered")
	}
}
