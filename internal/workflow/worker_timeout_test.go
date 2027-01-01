// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// An explicit 0 of the instance is unlimited, whatever the Fort says, for the runner,
// the worker's VM and its tool VM. A limit gives the VMs 7 minutes more than the runner.
func TestWorkerTimeoutUnlimitedOverridesNonZeroDefault(t *testing.T) {
	const fort = domain.DefaultWorkerTimeoutSeconds
	for name, c := range map[string]struct {
		fort     uint32
		config   string // more of the runtime config
		toolVM   string // more of tool_vm
		env      string
		vm, tool int
	}{
		"instance unlimited":              {fort: fort, config: `,"max_duration_sec":0`, env: "0"},
		"fort default":                    {fort: fort, env: "7200s", vm: 7620, tool: 7620},
		"null is left out":                {fort: fort, config: `,"max_duration_sec":null`, env: "7200s", vm: 7620, tool: 7620},
		"fort unlimited":                  {env: "0"},
		"instance limit, fort unlimited":  {config: `,"max_duration_sec":5400`, env: "5400s", vm: 5820, tool: 5820},
		"instance limit above the fort's": {fort: fort, config: `,"max_duration_sec":172800`, env: "172800s", vm: 173220, tool: 173220},
		"tool VM unlimited":               {fort: fort, toolVM: `,"max_duration_sec":0`, env: "7200s", vm: 7620},
		"tool VM limit":                   {config: `,"max_duration_sec":0`, toolVM: `,"max_duration_sec":60`, env: "0", tool: 60},
		"more than Nexus takes":           {fort: math.MaxUint32, env: "4294967295s", vm: math.MaxInt32, tool: math.MaxInt32},
		"runner's timeout pinned":         {fort: fort, config: `,"env":{"ADJUTANT_WORKER_TIMEOUT":"30m"}`, env: "30m", vm: 7620, tool: 7620},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t, `{"worker_identity":"app-dev","tool_vm":{"image":"img"`+c.toolVM+`}`+c.config+`}`, `{"combine_repo":"flow"}`, false)
			l := &toolLauncher{inspectingLauncher: newInspectingLauncher()}
			live := NewNexusLive(nil)
			live.SetWorkerTimeout(c.fort)
			// The daemon's own env doesn't pin the runner's timeout.
			f.svc.WithWorkers(l, WorkerDefaults{Image: "img", Env: map[string]string{EnvWorkerTimeout: "45m"}}).WithNexusLive(live)
			f.svc.workers.sync = true
			ctx := context.Background()
			f.transition(t, "trn_df_start")
			if len(l.spawns) != 1 {
				t.Fatalf("spawns = %d, want 1", len(l.spawns))
			}
			sp := l.spawns[0]
			if got := sp.Env["ADJUTANT_WORKER_TIMEOUT"]; got != c.env {
				t.Errorf("ADJUTANT_WORKER_TIMEOUT = %q, want %q", got, c.env)
			}
			if sp.MaxDurationSec != c.vm {
				t.Errorf("max_duration_sec of the VM = %d, want %d", sp.MaxDurationSec, c.vm)
			}
			if _, err := f.svc.CreateWorkerToolVM(ctx, WorkerToolVMRequest{WorkItemID: "wi_wk", CallerIDs: []string{"app-dev"}, SpawnAttemptID: sp.SpawnAttemptID}); err != nil {
				t.Fatal(err)
			}
			if got := l.specs[0].MaxDurationSec; got != c.tool {
				t.Errorf("max_duration_sec of the tool VM = %d, want %d", got, c.tool)
			}
		})
	}
}

func TestCheckMaxDuration(t *testing.T) {
	for config, ok := range map[string]bool{
		`{}`: true, `{"max_duration_sec":null}`: true, `{"max_duration_sec":0}`: true, `{"max_duration_sec":9999999999}`: true,
		`{"max_duration_sec":-1}`: false, `{"max_duration_sec":1.5}`: false, `{"max_duration_sec":"2h"}`: false,
	} {
		err := (&Service{live: NewNexusLive(nil)}).CheckInstanceRuntimeConfig([]domain.IntegrationConfig{{AdapterType: RuntimeAdapterType, Config: json.RawMessage(config)}})
		if (err == nil) != ok || err != nil && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", config, err)
		}
	}
}
