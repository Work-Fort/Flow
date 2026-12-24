// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestWorkSave_OnOperatorStop(t *testing.T) {
	const wip = "flow:wip/wi_wk"
	push := func(f *livenessFixture) { f.combine.tips[wip] = "new" }
	for name, tc := range map[string]struct {
		before string
		onStop func(*livenessFixture)
		stop   error
		pushed bool
		commit string
		err    string
	}{
		"pushed":                   {onStop: push, pushed: true, commit: "new"},
		"pushed again":             {before: "old", onStop: push, pushed: true, commit: "new"},
		"nothing pushed":           {},
		"only an earlier push":     {before: "old", commit: "old"},
		"Combine fails after stop": {onStop: func(f *livenessFixture) { f.combine.err = errors.New("combine is down") }, err: "combine is down"},
		"pushed, stop unconfirmed": {onStop: push, stop: errors.New("no answer"), pushed: true, commit: "new", err: "did not confirm the stop: no answer"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
			f.combine.tips = map[string]string{}
			if tc.before != "" {
				f.combine.tips[wip] = tc.before
			}
			f.transition(t, "trn_df_start")
			f.l.stopErr = tc.stop
			if tc.onStop != nil {
				f.l.onStop = func(context.Context) { tc.onStop(f) }
			}
			res, err := f.svc.StopItemWorker(context.Background(), "wi_wk", "alice")
			if err != nil || res.StopID == "" || res.WipBranch != "wip/wi_wk" || res.StopGraceSec != 90 {
				t.Fatalf("stop = %+v, %v", res, err)
			}
			f.combine.err = nil
			info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
			if err != nil || info.WorkSave == nil {
				t.Fatalf("inspect = %+v, %v", info, err)
			}
			got := info.WorkSave
			if got.StopID != res.StopID || got.Branch != "wip/wi_wk" || got.At == nil || got.Pushed != tc.pushed || got.Commit != tc.commit ||
				(got.Error == "") != (tc.err == "") || !strings.Contains(got.Error, tc.err) {
				t.Errorf("work save = %+v", got)
			}
			if info.State != "stopped" || !info.OperatorStopped || info.LastEvent != string(domain.AuditEventWorkerTornDown) {
				t.Errorf("the record changed the worker's state: %+v", info)
			}
			if tip := f.combine.tips[wip]; (info.WipBranch != nil) != (tip != "") || tip != "" && (info.WipBranch.Commit != tip || info.WipBranch.Name != "wip/wi_wk") {
				t.Errorf("wip branch = %+v, want %q", info.WipBranch, tip)
			}
		})
	}
}

// Only an operator's stop and restart get the long grace, also when Flow
// restarts before it stopped the worker.
func TestWorkSave_Grace(t *testing.T) {
	ctx := context.Background()
	f := newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.svc.WithWorkerSaveGrace(2 * time.Minute)
	f.transition(t, "trn_df_start")
	if _, err := f.svc.RestartItemWorker(ctx, "wi_wk", "alice"); err != nil {
		t.Fatal(err)
	}
	f.transition(t, "trn_df_review")
	if want := []time.Duration{2 * time.Minute, domain.WorkerStopGrace}; !slices.Equal(f.l.graces, want) {
		t.Fatalf("graces = %v, want %v", f.l.graces, want)
	}

	f = newLivenessFixture(t, `{}`, `{"combine_repo":"flow"}`)
	f.transition(t, "trn_df_start")
	if err := f.store.PutWorkerTeardown(ctx, &domain.WorkerTeardown{WorkItemID: "wi_wk", InstanceID: "ins_wk", Token: "t", SaveWork: true, NextRetryAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	f.svc = f.newService()
	f.svc.ReconcileWorkerTeardowns(ctx, true)
	if !slices.Equal(f.l.graces, []time.Duration{domain.DefaultWorkerSaveGrace}) {
		t.Fatalf("graces after a restart of Flow = %v", f.l.graces)
	}
	if info, err := f.svc.InspectItemWorker(ctx, "wi_wk"); err != nil || info.WorkSave == nil || info.WorkSave.StopID != "t" {
		t.Fatalf("inspect = %+v, %v", info, err)
	}
}

func TestValidateWorkerSaveGrace(t *testing.T) {
	for d, ok := range map[time.Duration]bool{0: false, 59 * time.Second: false, time.Minute: true, 90 * time.Second: true, 5 * time.Minute: true, 301 * time.Second: false} {
		if err := domain.ValidateWorkerSaveGrace(d); (err == nil) != ok || err != nil && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", d, err)
		}
	}
}
