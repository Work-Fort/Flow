// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestWorkerRoot_SentRecordedAndShown(t *testing.T) {
	const reason = "runner drops to 999"
	for _, tc := range []struct {
		name string
		cfg  map[string]any
		root bool
	}{
		{"unset", map[string]any{}, false},
		{"set", map[string]any{"allow_root": true, "allow_root_reason": reason}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeviceEnv(t)
			inst := e.instance(t, tc.cfg)
			item := e.start(t, inst, map[string]any{})
			check := func(what string, got map[string]any) {
				t.Helper()
				_, flag := got["allow_root"]
				_, why := got["allow_root_reason"]
				if flag != tc.root || why != tc.root || tc.root && (got["allow_root"] != true || got["allow_root_reason"] != reason) {
					t.Errorf("%s = %v, want allow_root %v", what, got, tc.root)
				}
			}

			eventually(t, "worker_spawned", func() bool { return len(e.audits(t, inst, "worker_spawned")) == 1 })
			e.nexus.with(func() {
				if len(e.nexus.bodies) != 1 {
					t.Fatalf("vm creates = %d, want 1", len(e.nexus.bodies))
				}
				check("vm create", e.nexus.bodies[0])
			})
			var info map[string]any
			if status, body, err := e.c.GetJSON("/v1/items/"+item+"/worker", &info); err != nil || status != http.StatusOK {
				t.Fatalf("worker: status=%d body=%s err=%v", status, body, err)
			}
			check("worker info, from the worker_spawned payload", info)
		})
	}
}

func TestWorkerRoot_ReasonRequired(t *testing.T) {
	e := newDeviceEnv(t)
	inst := e.instance(t, map[string]any{})
	bad := runtimeConfigs(map[string]any{"allow_root": true, "allow_root_reason": " "})
	refused := func(what string, status int, body []byte, err error) {
		t.Helper()
		if err != nil || status < 400 || status >= 500 || !strings.Contains(string(body), "allow_root_reason") {
			t.Errorf("%s: status=%d body=%s err=%v, want a refusal", what, status, body, err)
		}
	}
	status, body, err := e.c.PostJSON("/v1/instances", map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng",
		"name": "root", "integration_configs": bad}, nil)
	refused("create", status, body, err)
	status, body, err = e.c.PatchJSON("/v1/instances/"+inst, map[string]any{"integration_configs": bad}, nil)
	refused("update", status, body, err)
}
