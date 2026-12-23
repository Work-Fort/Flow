// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestHolds_PausedUnconfirmedReleaseWaitsForVMStop: Nexus pauses a held
// worker's VM (paused_unconfirmed). After the release Flow starts nothing for
// the worker until Nexus reports the VM stopped; then one start goes through
// with a new spawn attempt.
func TestHolds_PausedUnconfirmedReleaseWaitsForVMStop(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--hold-confirm-window", "1h",
			"--nexus-jobs-url", srv.URL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), person)
	flow := env.Daemon.BaseURL()

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"flow-dev"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Pause me"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	eventually(t, "the worker VM", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 1 })
	var vmID string
	nexus.with(func() {
		for name := range nexus.vms {
			vmID = name
		}
	})

	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "look"}, http.StatusCreated))
	eventually(t, "the Nexus hold", func() bool { _, holds, _ := nexus.snapshot(); return len(holds) == 1 })
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "vm.paused", map[string]any{
		"type": "paused", "vm_id": vmID, "state": "paused", "hold": map[string]any{"held": true, "generation": 1, "hold_id": h.HoldID},
	}); status != http.StatusNoContent {
		t.Fatalf("vm.paused: %d", status)
	}
	eventually(t, "paused_unconfirmed", func() bool {
		return decodeHold(t, expectStatus(t, env, "read", person, "GET", "/v1/holds/"+h.HoldID, nil, http.StatusOK)).State == "paused_unconfirmed"
	})
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })
	if _, _, rel := nexus.snapshot(); rel[0]["resume"] == true {
		t.Fatalf("release thawed the VM: %v", rel[0])
	}

	// No start before Nexus reports the VM stopped.
	restart := func() int {
		status, _, err := c.PostJSON("/v1/items/"+item.ID+"/worker/restart", map[string]any{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	if status := restart(); status < 400 {
		t.Fatalf("restart before the VM stopped: %d", status)
	}
	// Another VM's stop changes nothing.
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000002", "vm.stopped", map[string]any{
		"type": "stopped", "vm_id": "vm-other", "state": "stopped",
	}); status != http.StatusNoContent {
		t.Fatalf("vm.stopped (other): %d", status)
	}
	if status := restart(); status < 400 {
		t.Fatalf("restart after another VM stopped: %d", status)
	}
	time.Sleep(300 * time.Millisecond) // give a wrong start a chance to show
	if a, _, _ := nexus.snapshot(); len(a) != 1 {
		t.Fatalf("Flow started the worker before its VM stopped: attempts %v", a)
	}

	// The stop lets exactly one start through, with a new attempt.
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000003", "vm.stopped", map[string]any{
		"type": "stopped", "vm_id": vmID, "state": "stopped",
	}); status != http.StatusNoContent {
		t.Fatalf("vm.stopped: %d", status)
	}
	if status := restart(); status/100 != 2 {
		t.Fatalf("restart after the VM stopped: %d", status)
	}
	eventually(t, "the fresh start", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 2 })
	time.Sleep(300 * time.Millisecond)
	a, _, _ := nexus.snapshot()
	if len(a) != 2 || a[1] == a[0] {
		t.Fatalf("attempts = %v, want one more with a new spawn attempt", a)
	}
	var cur struct {
		Active bool `json:"active"`
	}
	if err := json.Unmarshal(expectStatus(t, env, "active", person, "GET", "/v1/holds?target=worker:wkr_"+item.ID+"&active=true", nil, http.StatusOK), &cur); err != nil || cur.Active {
		t.Fatalf("active hold after release: %+v %v", cur, err)
	}
}

// TestHolds_PausedUnconfirmedReleaseVMReadFallback: no stop event reaches
// Flow. It reads the VM from Nexus itself: while the VM is paused nothing
// starts; once Nexus shows it stopped, one start goes through with a new
// spawn attempt.
func TestHolds_PausedUnconfirmedReleaseVMReadFallback(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--hold-confirm-window", "1h",
			"--hold-stop-poll", "100ms",
			"--nexus-jobs-url", srv.URL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), person)
	flow := env.Daemon.BaseURL()

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"flow-dev"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Pause me"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	eventually(t, "the worker VM", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 1 })
	var vmID string
	nexus.with(func() {
		for name := range nexus.vms {
			vmID = name
		}
	})

	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "look"}, http.StatusCreated))
	eventually(t, "the Nexus hold", func() bool { _, holds, _ := nexus.snapshot(); return len(holds) == 1 })
	nexus.with(func() { nexus.vms[vmID] = "paused" })
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "vm.paused", map[string]any{
		"type": "paused", "vm_id": vmID, "state": "paused", "hold": map[string]any{"held": true, "generation": 1, "hold_id": h.HoldID},
	}); status != http.StatusNoContent {
		t.Fatalf("vm.paused: %d", status)
	}
	eventually(t, "paused_unconfirmed", func() bool {
		return decodeHold(t, expectStatus(t, env, "read", person, "GET", "/v1/holds/"+h.HoldID, nil, http.StatusOK)).State == "paused_unconfirmed"
	})
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })

	restart := func() int {
		status, _, err := c.PostJSON("/v1/items/"+item.ID+"/worker/restart", map[string]any{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	// Several VM reads see the VM paused: nothing starts.
	time.Sleep(500 * time.Millisecond)
	if status := restart(); status < 400 {
		t.Fatalf("restart while the VM is paused: %d", status)
	}
	if a, _, _ := nexus.snapshot(); len(a) != 1 {
		t.Fatalf("Flow started the worker before its VM stopped: attempts %v", a)
	}

	// Nexus now shows the VM stopped, with no webhook: one start, new attempt.
	nexus.with(func() { nexus.vms[vmID] = "stopped" })
	eventually(t, "the restart after the VM read", func() bool { return restart()/100 == 2 })
	eventually(t, "the fresh start", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 2 })
	time.Sleep(300 * time.Millisecond)
	a, _, _ := nexus.snapshot()
	if len(a) != 2 || a[1] == a[0] {
		t.Fatalf("attempts = %v, want one more with a new spawn attempt", a)
	}
}
