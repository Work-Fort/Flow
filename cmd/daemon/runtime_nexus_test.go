// SPDX-License-Identifier: Apache-2.0

//go:build !e2e

package daemon

import (
	"maps"
	"testing"

	"github.com/Work-Fort/Flow/internal/infra/runtime/nexus"
)

var wantNexusWorkerEnv = map[string]string{
	"ADJUTANT_CLAUDE_CONFIG_DIR": "/tmp/claude",
	"ADJUTANT_GEMINI_DIR":        "/tmp/gemini",
	"ALLOT_STATE_DIR":            "/tmp/allot-state",
}

func TestNexusWorkerEnvDefaults(t *testing.T) {
	cfg, err := inject(t, map[string]string{"FLOW_WORKER_RUNTIME": "nexus", "FLOW_NEXUS_URL": "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	env := cfg.WorkerDefaults.Env
	if !maps.Equal(env, wantNexusWorkerEnv) {
		t.Errorf("worker env = %v, want %v", env, wantNexusWorkerEnv)
	}
	if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Error("CLAUDE_CONFIG_DIR must not be set")
	}

	if err := injectRouting(&cfg, "svc", nil); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(cfg.WorkerDefaults.Env, wantNexusWorkerEnv) {
		t.Errorf("worker env after routing = %v, want %v", cfg.WorkerDefaults.Env, wantNexusWorkerEnv)
	}
}

func TestDefaultNexusWorkerEnvIsFresh(t *testing.T) {
	a := nexus.DefaultWorkerEnv()
	a["ALLOT_STATE_DIR"] = "/state/allot"
	a["EXTRA"] = "x"
	if b := nexus.DefaultWorkerEnv(); !maps.Equal(b, wantNexusWorkerEnv) {
		t.Errorf("second call = %v, want %v (shared map mutated)", b, wantNexusWorkerEnv)
	}

	first, err := inject(t, map[string]string{"FLOW_NEXUS_URL": "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	first.WorkerDefaults.Env["ADJUTANT_CLAUDE_CONFIG_DIR"] = "/state/claude"
	second, err := inject(t, map[string]string{"FLOW_NEXUS_URL": "http://127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(second.WorkerDefaults.Env, wantNexusWorkerEnv) {
		t.Errorf("second inject env = %v, want %v", second.WorkerDefaults.Env, wantNexusWorkerEnv)
	}
}
