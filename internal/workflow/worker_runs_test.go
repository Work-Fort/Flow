// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// runs returns "<outcome> <who> <exit code> <reason> <transition>" of each run,
// and checks that inspect shows the same runs.
func (f *livenessFixture) runs(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	runs, err := f.svc.ItemWorkerRuns(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.svc.InspectItemWorker(ctx, "wi_wk")
	if err != nil {
		t.Fatal(err)
	}
	if len(info.Runs) != len(runs) {
		t.Fatalf("inspect shows %d runs, want %d", len(info.Runs), len(runs))
	}
	var out []string
	for i, r := range runs {
		if r.ID == "" || r.SpawnedAt.IsZero() || r.ID != info.Runs[i].ID {
			t.Fatalf("run %d = %+v; inspect has %+v", i, r, info.Runs[i])
		}
		if (r.EndedAt == nil) != (r.Outcome == domain.WorkerRunRunning) || r.EndedAt != nil && r.EndedAt.Before(r.SpawnedAt) {
			t.Fatalf("run %d ended at %v: %+v", i, r.EndedAt, r)
		}
		code := "-"
		if r.ExitCode != nil {
			code = fmt.Sprint(*r.ExitCode)
		}
		out = append(out, strings.Join([]string{string(r.Outcome), r.EndedBy, code, r.Reason, r.TransitionID}, "|"))
	}
	return out
}

func (f *livenessFixture) wantRuns(t *testing.T, want ...string) {
	t.Helper()
	if got := f.runs(t); !slices.Equal(got, want) {
		t.Fatalf("runs = %q\nwant   %q", got, want)
	}
}

func runsFixture(t *testing.T, store domain.Store) *livenessFixture {
	t.Helper()
	f := &livenessFixture{workerFixture: newWorkerFixtureOn(t, store, `{}`, `{"combine_repo":"flow"}`, false), l: newInspectingLauncher(), chat: &recordingChat{}}
	f.svc = f.newService()
	return f
}

func TestWorkerRuns_ReworkKeepsBothRuns(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		f.wantRuns(t)
		f.transition(t, "trn_df_start")
		f.wantRuns(t, "running||-||")
		f.transition(t, "trn_df_review")
		f.transition(t, "trn_df_gate")
		f.reject(t)
		f.wantRuns(t, "handed_in||-||trn_df_review", "running||-||")
		f.transition(t, "trn_df_requeue")
		f.wantRuns(t, "handed_in||-||trn_df_review", "withdrawn||-||trn_df_requeue")
	})
}

func TestWorkerRuns_Outcomes(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := runsFixture(t, store)
		ctx := context.Background()
		restart := func() {
			t.Helper()
			if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
				t.Fatal(err)
			}
		}
		die := func(code int, reason, logs string) {
			t.Helper()
			f.l.set(func() { f.l.logs["wi_wk"] = logs })
			f.l.kill("wi_wk", code, reason)
			f.svc.SweepWorkerLiveness(ctx)
		}
		const timeout = "2026/12/24 10:00:00 adjutant-acp: worker: worker timeout (45m0s) exceeded; work item wi_wk was NOT handed in\n"

		f.transition(t, "trn_df_start")
		restart()
		want := []string{"stopped|alice|-|restarted|"}
		f.wantRuns(t, append(want, "running||-||")...)
		die(3, "oom", "boom\n")
		want = append(want, "crashed||3|oom|")
		f.wantRuns(t, want...)
		restart() // does not change the end of the crashed run
		die(1, "", "working\n"+timeout)
		want = append(want, "timeout||1||")
		f.wantRuns(t, want...)
		restart()
		die(1, "", timeout+strings.Repeat("later output\n", timeoutLogLines)) // only printed by the agent
		want = append(want, "crashed||1||")
		f.wantRuns(t, want...)
		restart()
		if _, err := f.svc.StopItemWorker(ctx, "wi_wk", "bob"); err != nil {
			t.Fatal(err)
		}
		want = append(want, "stopped|bob|-||")
		f.wantRuns(t, want...)

		if _, err := f.svc.ItemWorkerRuns(ctx, "wi_none"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("runs of an unknown item: %v", err)
		}
	})
}

func TestWorkerRuns_AdoptedWorkerKeepsItsRun(t *testing.T) {
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	spec := domain.WorkerSpec{WorkItemID: "wi_wk", InstanceID: "ins_wk", Routing: &domain.WorkerRouting{Model: "model-a"}}
	f.svc.workerSpawned(ctx, inst, spec, "", domain.WorkerHandle{VMID: "vm1"}, false)
	f.svc.workerSpawned(ctx, inst, spec, "", domain.WorkerHandle{VMID: "vm1"}, true)
	f.wantRuns(t, "running||-||")
	f.svc.workerSpawned(ctx, inst, spec, "", domain.WorkerHandle{VMID: "vm2"}, true) // its start was not recorded
	f.wantRuns(t, "unknown||-||", "running||-||")
	runs, err := f.svc.ItemWorkerRuns(ctx, "wi_wk")
	if err != nil || runs[1].Model != "model-a" || runs[1].VMID != "vm2" {
		t.Fatalf("runs = %+v, %v", runs[1], err)
	}
}

func TestWorkerModel(t *testing.T) {
	for _, kind := range []domain.AgentProviderKind{domain.AgentProviderAnthropic, domain.AgentProviderClaude, domain.AgentProviderAntigravity} {
		p := &domain.AgentProvider{ID: "p", Kind: kind, Model: "model-b"}
		env, _ := providerEnv(p)
		if got := workerModel(domain.WorkerSpec{AgentProviderID: "p", Env: env, SignIn: signInWorker(p, true)}); got != "model-b" {
			t.Errorf("%s: model = %q", kind, got)
		}
	}
	if got := workerModel(domain.WorkerSpec{Env: map[string]string{"ANTHROPIC_MODEL": "x"}}); got != "" {
		t.Errorf("without a provider: model = %q", got)
	}
}
