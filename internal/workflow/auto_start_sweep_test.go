// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

// setMode replaces the runtime config of ins_wk.
func (f *unblockFixture) setMode(t *testing.T, cfg string) {
	t.Helper()
	ctx := context.Background()
	inst, err := f.store.GetInstance(ctx, "ins_wk")
	if err != nil {
		t.Fatal(err)
	}
	for i := range inst.IntegrationConfigs {
		if inst.IntegrationConfigs[i].AdapterType == RuntimeAdapterType {
			inst.IntegrationConfigs[i].Config = json.RawMessage(cfg)
		}
	}
	if err := f.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
}

// lose closes blockers without anything reacting to it, as when Flow stops at
// that moment.
func (f *unblockFixture) lose(t *testing.T, ids ...string) {
	t.Helper()
	f.setMode(t, `{"auto_start":false}`)
	f.close(t, ids...)
	f.setMode(t, unblockedCfg)
}

func (f *unblockFixture) sweep() {
	f.svc.RunAutoStart(context.Background())
	f.svc.WaitAutoStart()
	f.svc.WaitWorkers()
}

func (f *unblockFixture) sweptAudits(t *testing.T) int {
	t.Helper()
	evs, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{
		WorkflowID: "ins_wk", EventType: string(domain.AuditEventWorkItemAutoStarted)})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range evs {
		var p struct {
			Reason string `json:"reason"`
			Sweep  bool   `json:"sweep"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if p.Sweep && p.Reason == "unblocked" {
			n++
		}
	}
	return n
}

func TestUnblockedSweep_StartsLostItem(t *testing.T) {
	for _, step := range []string{"stp_df_triage", "stp_df_in_progress"} {
		t.Run(step, func(t *testing.T) {
			f := newUnblockFixture(t, unblockedCfg)
			f.blocked(t, step, nil)
			f.lose(t, "wi_b1", "wi_b2")
			f.want(t, step, 0)
			f.sweep()
			w := f.want(t, "stp_df_in_progress", 1)
			parked := step == "stp_df_in_progress"
			if got := stringField(w.Fields, "unblocked_by"); parked && got != "wi_b2 (Title wi_b2) is done; done before it: wi_b1" {
				t.Errorf("unblocked_by = %q", got)
			}
			a := f.audits(t)
			if len(a) != 1 || !a[0].Started || a[0].Resumed != parked || f.sweptAudits(t) != 1 {
				t.Errorf("audits = %+v", a)
			}
			if n := f.posts("▶️ started wi_a (Title wi_a): its last blocker wi_b2 is done"); n != 1 {
				t.Errorf("posts = %d in %+v", n, f.chat.notices)
			}
			f.sweep() // nothing is left to start
			f.want(t, "stp_df_in_progress", 1)
		})
	}
}

func TestUnblockedSweep_NotStarted(t *testing.T) {
	human := func(w *domain.WorkItem) {
		w.Fields = json.RawMessage(`{"combine_branch":"feat/x","waiting_on_human":true}`)
	}
	both := []string{"wi_b1", "wi_b2"}
	for name, tc := range map[string]struct {
		step   string
		mut    func(*domain.WorkItem)
		closed []string
		mode   string
	}{
		"open blocker":         {"stp_df_triage", nil, both[:1], unblockedCfg},
		"open blocker, parked": {"stp_df_in_progress", nil, both[:1], unblockedCfg},
		"icebox":               {"stp_df_triage", func(w *domain.WorkItem) { w.Bucket = domain.BucketIcebox }, both, unblockedCfg},
		"human":                {"stp_df_triage", human, both, unblockedCfg},
		"human, parked":        {"stp_df_in_progress", human, both, unblockedCfg},
		"umbrella":             {"stp_df_triage", asUmbrella, both, unblockedCfg},
		"umbrella, parked":     {"stp_df_in_progress", asUmbrella, both, unblockedCfg},
		"no worker":            {"stp_df_triage", withoutWorker, both, unblockedCfg},
		"no worker, parked":    {"stp_df_in_progress", withoutWorker, both, unblockedCfg},
		"review step":          {"stp_df_local_review", nil, both, unblockedCfg},
		"mode false":           {"stp_df_triage", nil, both, `{"auto_start":false}`},
		"mode true, parked":    {"stp_df_in_progress", nil, both, `{"auto_start":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUnblockFixture(t, unblockedCfg)
			f.blocked(t, tc.step, tc.mut)
			f.lose(t, tc.closed...)
			f.setMode(t, tc.mode)
			f.sweep()
			f.want(t, tc.step, 0)
			if n := f.sweptAudits(t); n != 0 {
				t.Errorf("audits = %d", n)
			}
		})
	}
}

func TestUnblockedSweep_NoLink(t *testing.T) {
	for _, step := range []string{"stp_df_triage", "stp_df_in_progress"} {
		f := newUnblockFixture(t, unblockedCfg)
		f.create(t, &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", CurrentStepID: step})
		f.sweep()
		f.want(t, step, 0)
	}
}

// Only lost starts are made up for: what people did after the last blocker was
// done stays, and a running worker is not replaced.
func TestUnblockedSweep_NotLost(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		prepare func(*testing.T, *unblockFixture)
		spawns  int
	}{
		"still running": {func(t *testing.T, f *unblockFixture) { f.lose(t, "wi_b1", "wi_b2") }, 1},
		"exited before the blockers": {func(t *testing.T, f *unblockFixture) {
			f.exit("wi_a")
			f.lose(t, "wi_b1", "wi_b2")
		}, 2},
		"restarted after them, then exited": {func(t *testing.T, f *unblockFixture) {
			f.lose(t, "wi_b1", "wi_b2")
			if _, err := f.svc.RestartItemWorker(ctx, "wi_a", "lead"); err != nil {
				t.Fatal(err)
			}
			f.svc.WaitWorkers()
			f.exit("wi_a")
		}, 2},
		"stopped after them": {func(t *testing.T, f *unblockFixture) {
			f.lose(t, "wi_b1", "wi_b2")
			if _, err := f.svc.StopItemWorker(ctx, "wi_a", "lead"); err != nil {
				t.Fatal(err)
			}
			f.svc.WaitWorkers()
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := parkedAfterWorker(t)
			tc.prepare(t, f)
			f.sweep()
			f.want(t, "stp_df_in_progress", tc.spawns)
		})
	}
}

func (f *unblockFixture) exit(id string) {
	st := f.l.status[id]
	st.State = domain.WorkerStateExited
	f.l.status[id] = st
}

func TestUnblockedSweep_Limit(t *testing.T) {
	f := newUnblockFixture(t, unblockedCfg)
	f.create(t, &domain.WorkItem{ID: "wi_b1", InstanceID: "ins_other", CurrentStepID: "stp_df_github_pr_open"})
	for i := range 5 {
		f.create(t, &domain.WorkItem{ID: fmt.Sprintf("wi_%d", i), InstanceID: "ins_wk", CurrentStepID: "stp_df_triage"}, "wi_b1")
	}
	f.lose(t, "wi_b1")
	f.setMode(t, `{"auto_start":"unblocked","notify_channel":"flow","unblocked_sweep_limit":2}`)
	for i, want := range []struct{ started, left int }{{2, 3}, {4, 1}, {5, 0}} {
		f.sweep()
		if n := f.sweptAudits(t); n != want.started {
			t.Errorf("sweep %d: started = %d, want %d", i, n, want.started)
		}
		if n := f.posts(fmt.Sprintf("%d more unblocked item(s) not started", want.left)); (n == 1) != (want.left > 0) {
			t.Errorf("sweep %d: posts of %d left = %d in %+v", i, want.left, n, f.chat.notices)
		}
	}
}

func TestUnblockedSweep_LimitConfig(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	for cfg, want := range map[string]int{`{}`: 10, `{"unblocked_sweep_limit":3}`: 3, `{"unblocked_sweep_limit":0}`: 0} {
		configs := []domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}}
		if err := svc.CheckInstanceAutoStart(configs); errors.Is(err, domain.ErrValidation) != (want < 1) {
			t.Errorf("%s: err = %v", cfg, err)
		}
		if got, _ := runtimeConfig(&domain.WorkflowInstance{IntegrationConfigs: configs}); got.unblockedSweepLimit() != want {
			t.Errorf("%s: limit = %d, want %d", cfg, got.unblockedSweepLimit(), want)
		}
	}
}
