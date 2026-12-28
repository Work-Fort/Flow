// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func TestCheckInstanceWorkerRoot(t *testing.T) {
	svc := New(nil, nil, evaluators.New())
	for cfg, ok := range map[string]bool{
		`{}`:                   true,
		`{"allow_root":false}`: true,
		`{"allow_root":false,"allow_root_reason":""}`:            true,
		`{"allow_root":true,"allow_root_reason":"drops to 999"}`: true,
		`{"allow_root":true}`:                                    false,
		`{"allow_root":true,"allow_root_reason":""}`:             false,
		`{"allow_root":true,"allow_root_reason":" \t"}`:          false,
		`{"allow_root_reason":"drops to 999"}`:                   false,
		`{"allow_root":"yes","allow_root_reason":"x"}`:           false,
		`{"allow_root":true,"allow_root_reason":1}`:              false,
	} {
		err := svc.CheckInstanceWorkerRoot([]domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(cfg)}})
		if ok && err != nil || !ok && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: err = %v, want ok = %v", cfg, err, ok)
		}
	}
}

func TestWorkers_AllowRoot(t *testing.T) {
	for _, tc := range []struct {
		name, cfg string
		want      domain.WorkerRoot
	}{
		{"off by default", `{}`, domain.WorkerRoot{}},
		{"on", `{"allow_root":true,"allow_root_reason":" drops to 999 "}`, domain.WorkerRoot{AllowRoot: true, AllowRootReason: "drops to 999"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWorkerFixture(t, tc.cfg, `{"combine_repo":"flow"}`, false)
			f.transition(t, "trn_df_start")
			if len(f.launcher.spawns) != 1 || f.launcher.spawns[0].WorkerRoot != tc.want {
				t.Fatalf("spawns = %+v, want root %+v", f.launcher.spawns, tc.want)
			}
		})
	}
}

// The audit event and the worker's info tell what the VM really has, which for
// an adopted worker can differ from the config.
func TestWorkers_AllowRootRecordedFromHandle(t *testing.T) {
	root := domain.WorkerRoot{AllowRoot: true, AllowRootReason: "drops to 999"}
	for _, tc := range []struct{ spec, handle domain.WorkerRoot }{{root, root}, {root, domain.WorkerRoot{}}, {domain.WorkerRoot{}, root}} {
		f := newWorkerFixture(t, `{}`, `{}`, false)
		f.svc.workerSpawned(context.Background(), nil, domain.WorkerSpec{WorkItemID: "wi_wk", InstanceID: "ins_wk", WorkerRoot: tc.spec}, "",
			domain.WorkerHandle{VMName: "worker-wi_wk", WorkerRoot: tc.handle}, true)
		p := spawnedPayload(t, f.store, "wi_wk")
		if _, set := p["allow_root"]; set != tc.handle.AllowRoot || (set && (p["allow_root"] != true || p["allow_root_reason"] != tc.handle.AllowRootReason)) {
			t.Errorf("worker_spawned = %v, want root %+v", p, tc.handle)
		}
		info, err := f.svc.InspectItemWorker(context.Background(), "wi_wk")
		if err != nil || info.AllowRoot != tc.handle.AllowRoot || info.AllowRootReason != tc.handle.AllowRootReason {
			t.Errorf("info = %+v, %v, want root %+v", info, err, tc.handle)
		}
	}
}
