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
		var pending domain.WorkerRun
		f.svc.workers.launcher = &hookLauncher{inspectingLauncher: f.l, before: func() {
			during, pending = f.startRecord(t), *f.runRecords(t, 1)[0]
		}}
		f.transition(t, "trn_df_start")

		id := f.startedRunIDs(t, 1)[0]
		if during == nil || during.RunID != id {
			t.Fatalf("record during the start = %+v, want run %s", during, id)
		}
		if pending.ID != id || pending.Outcome != domain.WorkerRunPending || pending.ProjectID != "prj_1" || pending.TeamID != "tm_own" || pending.VMID != "" {
			t.Errorf("run during the start = %+v, want %s of prj_1 and tm_own, pending", pending, id)
		}
		if env := f.l.spawns[0].Env; env[EnvTeamID] != "tm_own" || env[EnvProjectID] != "prj_1" {
			t.Errorf("worker has team %q and project %q", env[EnvTeamID], env[EnvProjectID])
		}
		r := f.runRecords(t, 1)[0]
		if r.ID != id || r.Outcome != domain.WorkerRunRunning || r.VMID != "vm-1" || r.ProjectID != "prj_1" || r.TeamID != "tm_own" || r.SpawnedAt.Before(pending.SpawnedAt) {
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
				first := f.runRecords(t, 1)[0]
				if first.Outcome != domain.WorkerRunPending || first.VMID != "" {
					t.Errorf("run of the waiting start = %+v, want it pending", first)
				}
				f.svc = f.newService() // Flow restarts while it waits
				f.svc.retryQueuedSpawns(spawnWake{all: true})
				f.l.spawnErr = nil
				f.svc.retryQueuedSpawns(spawnWake{all: true})

				ids := f.startedRunIDs(t, 3)
				if ids[0] != ids[1] || ids[1] != ids[2] {
					t.Errorf("run IDs = %v, want one", ids)
				}
				if r := f.runRecords(t, 1)[0]; r.ID != ids[0] || r.ID != first.ID || r.Outcome != domain.WorkerRunRunning || r.VMID != "vm-1" {
					t.Errorf("run = %+v, want %s, running on vm-1", r, ids[0])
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

// Neither the instance's config nor the daemon's can say which run a worker is,
// or claim what only Flow and the worker's runner may.
func TestWorkerRunID_OverConfig(t *testing.T) {
	f := newLivenessFixture(t, `{"env":{"FLOW_WORKER_RUN_ID":"run_forged","FLOW_TEAM_ID":"forged","FLOW_PROJECT_ID":"forged",
		"FLOW_ISOLATED_TRANSCRIPT_STATE":"1","ALLOT_SINGLE_RUN":"1","KEPT":"1"}}`, `{"combine_repo":"flow","FLOW_TEAM_ID":"forged"}`)
	f.svc.workers.defaults.Env = map[string]string{"FLOW_PROJECT_ID": "forged", "ALLOT_SINGLE_RUN": "1"}
	f.transition(t, "trn_df_start")
	if id := f.startedRunIDs(t, 1)[0]; id == "run_forged" || f.runRecords(t, 1)[0].ID != id {
		t.Errorf("run = %s", id)
	}
	env := f.l.spawns[0].Env
	if env[EnvTeamID] != "team_1" || env["KEPT"] != "1" {
		t.Errorf("env = %v, want team_1 and the other settings", env)
	}
	// The instance has no project, and the launcher alone knows the mounts.
	for _, k := range []string{EnvProjectID, domain.EnvIsolatedTranscripts, domain.EnvAllotSingleRun} {
		if v, ok := env[k]; ok {
			t.Errorf("%s = %q, want it unset", k, v)
		}
	}
}

// A start that is tried again after its instance moved is still the same run, of
// the same project and team, for the worker too.
func TestWorkerRunID_MoveBetweenTries(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		f.addProjects(t, "prj_1", "prj_2")
		f.moveInstance(t, "team_1", "prj_1")
		f.l.spawnErr = domain.ErrRuntimeUnavailable
		f.transition(t, "trn_df_start")
		f.moveInstance(t, "team_2", "prj_2")
		f.l.spawnErr = nil
		f.svc.retryQueuedSpawns(spawnWake{all: true})

		f.startedRunIDs(t, 2)
		r := f.runRecords(t, 1)[0]
		env := f.l.spawns[1].Env
		if r.ProjectID != "prj_1" || r.TeamID != "team_1" || env[EnvProjectID] != "prj_1" || env[EnvTeamID] != "team_1" {
			t.Errorf("run = %+v, worker has %s and %s; want prj_1 and team_1", r, env[EnvProjectID], env[EnvTeamID])
		}
	})
}

// A start that ends without a worker ends its run, under the same ID.
func TestWorkerRunID_NeverStarted(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		then func(t *testing.T, f *livenessFixture)
		want domain.WorkerRunOutcome
	}{
		"start failed": {err: errors.New("bad image"), want: domain.WorkerRunFailed},
		"item moved on": {err: domain.ErrRuntimeUnavailable, want: domain.WorkerRunWithdrawn,
			then: func(t *testing.T, f *livenessFixture) { f.transition(t, "trn_df_review") }},
		"stopped": {err: domain.ErrRuntimeUnavailable, want: domain.WorkerRunStopped,
			then: func(t *testing.T, f *livenessFixture) {
				if _, err := f.svc.StopItemWorker(context.Background(), "wi_wk", "bob"); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, store domain.Store) {
				f := runsFixture(t, store)
				f.l.spawnErr = tc.err
				f.transition(t, "trn_df_start")
				if tc.then != nil {
					tc.then(t, f)
				}
				id := f.startedRunIDs(t, 1)[0]
				if r := f.runRecords(t, 1)[0]; r.ID != id || r.Outcome != tc.want || r.EndedAt == nil || r.VMID != "" {
					t.Errorf("run = %+v, want %s, %s", r, id, tc.want)
				}
			})
		})
	}
}

// failingRuns cannot store runs.
type failingRuns struct{ domain.Store }

func (failingRuns) AddWorkerRun(context.Context, *domain.WorkerRun) error {
	return errors.New("disk full")
}

// No worker runs without a stored run; the start is tried again.
func TestWorkerRunID_NoStartWithoutRun(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	store := f.store
	f.store = failingRuns{store}
	f.svc = f.newService()
	f.transition(t, "trn_df_start")
	f.startedRunIDs(t, 0)
	waiting := f.startRecord(t)
	f.store = store
	f.svc = f.newService()
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	if id := f.startedRunIDs(t, 1)[0]; waiting == nil || waiting.RunID != id || f.runRecords(t, 1)[0].ID != id {
		t.Errorf("run = %s, waiting start = %+v", id, waiting)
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
}

// A persistent agent is no worker run, whatever its wake spec or the daemon's
// worker env says.
func TestWorkerRunID_NotForAgents(t *testing.T) {
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	reserved := []string{"FLOW_WORKER_RUN_ID", "FLOW_TEAM_ID", "FLOW_PROJECT_ID", "FLOW_ISOLATED_TRANSCRIPT_STATE", "ALLOT_SINGLE_RUN"}
	wake := map[string]string{"ROLE": "helper"}
	for _, k := range reserved {
		wake[k], svc.workers.defaults.Env[k] = "1", "1"
		if agentEnvAllowed(k) || agentEnvAllowed(strings.ToLower(k)) {
			t.Errorf("a wake spec may set %s", k)
		}
	}
	if _, err := svc.StartAgent(context.Background(), "helper", &domain.AgentWakeSpec{Env: wake}); err != nil {
		t.Fatal(err)
	}
	env := rt.created[0].Env
	for _, k := range reserved {
		if v, ok := env[k]; ok {
			t.Errorf("%s = %q, want it unset", k, v)
		}
	}
	if env["ROLE"] != "helper" {
		t.Errorf("env = %v", env)
	}
}
