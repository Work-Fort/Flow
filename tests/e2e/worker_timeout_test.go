// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// The flag seeds the worker timeout once. From then on it changes over the API and the
// command, up to any length, and 0 stays visible as unlimited.
func TestWorkerTimeout_SeedChangeRestart(t *testing.T) {
	for _, tt := range []struct {
		flags []string
		want  string
	}{{nil, "7200"}, {[]string{"--nexus-vm-max-duration-sec=0"}, "0"}, {[]string{"--nexus-vm-max-duration-sec=172800"}, "172800"}} {
		t.Run("seed "+tt.want, func(t *testing.T) {
			env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [
				{"project": "*", "principals": ["admin"], "capabilities": ["*"]}]}`)), harness.WithEnvExtraArgs(tt.flags...))
			t.Cleanup(func() { env.Cleanup(t) })
			f := flowCLI{env, t.TempDir()}
			c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("admin", "admin", "admin", "user"))
			type settings struct {
				Settings map[string]json.RawMessage `json:"settings"`
				Saved    string                     `json:"saved_revision"`
			}
			get := func() (s settings) {
				t.Helper()
				if status, body, err := c.GetJSON(settingsPath, &s); err != nil || status != http.StatusOK {
					t.Fatalf("get: %d %s %v", status, body, err)
				}
				return s
			}
			if got := get(); string(got.Settings["worker_timeout_seconds"]) != tt.want {
				t.Fatalf("seed = %s, want %s", got.Settings["worker_timeout_seconds"], tt.want)
			}
			for _, seconds := range []int{0, 7200, 5400, 172800} {
				change := map[string]any{"expected_revision": get().Saved, "worker_timeout_seconds": seconds}
				if status, body, err := c.PatchJSON(settingsPath, change, nil); err != nil || status != http.StatusOK {
					t.Fatalf("patch %d: %d %s %v", seconds, status, body, err)
				}
				if got := get(); string(got.Settings["worker_timeout_seconds"]) != fmt.Sprint(seconds) {
					t.Errorf("after patching %d: %s", seconds, got.Settings["worker_timeout_seconds"])
				}
			}
			f.ok(t, "admin", "settings", "runtime", "set", "--worker-timeout", "90m")
			env.Daemon.Restart(t, "--nexus-vm-max-duration-sec=60")
			f.env = env
			if out := f.ok(t, "admin", "settings", "runtime", "get"); !strings.Contains(out, "1 hour 30 minutes") {
				t.Errorf("after a restart with another flag:\n%s", out)
			}
			if out := f.ok(t, "admin", "settings", "runtime", "set", "--worker-timeout", "unlimited"); !strings.Contains(out, "Unlimited") {
				t.Errorf("unlimited:\n%s", out)
			}
			f.fails(t, "negative", "admin", "settings", "runtime", "set", "--worker-timeout=-1h")
		})
	}
}

// The timeout of an instance changes without touching the rest of its configs.
func TestWorkerTimeout_Instance(t *testing.T) {
	f, c := newFlowCLI(t)
	type config struct {
		ID      string         `json:"id"`
		Adapter string         `json:"adapter_type"`
		Config  map[string]any `json:"config"`
	}
	type instance struct {
		ID      string   `json:"id"`
		Configs []config `json:"integration_configs"`
	}
	create := func(name string, configs ...map[string]any) (inst instance) {
		t.Helper()
		if status, body, err := c.PostJSON("/v1/instances", map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team",
			"name": name, "integration_configs": configs}, &inst); err != nil || status != http.StatusCreated {
			t.Fatalf("create: %d %s %v", status, body, err)
		}
		return inst
	}
	byAdapter := func(id string) map[string]config {
		t.Helper()
		var inst instance
		if status, body, err := c.GetJSON("/v1/instances/"+id, &inst); err != nil || status != http.StatusOK {
			t.Fatalf("get: %d %s %v", status, body, err)
		}
		out := map[string]config{}
		for _, ic := range inst.Configs {
			out[ic.Adapter] = ic
		}
		return out
	}

	inst := create("timed", map[string]any{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
		map[string]any{"adapter_type": "runtime", "config": map[string]any{"cores": 2, "env": map[string]any{"A": "b"}}})
	before := byAdapter(inst.ID)
	for _, tt := range []struct {
		value string
		want  any
	}{{"4h", 14400.0}, {"unlimited", 0.0}, {"inherit", nil}} {
		f.ok(t, "admin", "instances", "update", inst.ID, "--worker-timeout", tt.value)
		got := byAdapter(inst.ID)
		if v := got["runtime"].Config["max_duration_sec"]; v != tt.want {
			t.Errorf("%s: max_duration_sec = %v, want %v", tt.value, v, tt.want)
		}
		delete(got["runtime"].Config, "max_duration_sec")
		if !reflect.DeepEqual(got, before) {
			t.Errorf("%s: configs = %+v, want %+v", tt.value, got, before)
		}
	}

	bare := create("workerless")
	f.fails(t, "no runtime config", "admin", "instances", "update", bare.ID, "--worker-timeout", "4h")
	if got := byAdapter(bare.ID); len(got) != 0 {
		t.Errorf("a timeout gave the instance configs: %+v", got)
	}
}
