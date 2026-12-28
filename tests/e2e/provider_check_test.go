// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestProviderTest covers a test call from the API to the engine: its results,
// the provider's status, waiting work, and a restart in the middle of a test.
func TestProviderTest(t *testing.T) {
	const key, baseURL = "sk-e2e-tested-key", "http://tested-model.invalid:11434/v1"
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	peerSrv := httptest.NewServer(&peerStub{git: http.NotFoundHandler(), sharkfin: http.NotFoundHandler(), mints: map[string]string{}})
	defer peerSrv.Close()
	engine, sock := startLocalEngine(t)
	state := t.TempDir()
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-native-worker-image", seedWorkerImg))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))

	var inst, item, provider struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	expect(t, human, http.StatusCreated, "POST", "/v1/agent-providers", map[string]any{
		"name": "e2e", "kind": "openai_compatible", "model": "qwen", "base_url": baseURL, "secret": key,
	}, &provider)
	path := "/v1/agent-providers/" + provider.ID
	expect(t, human, http.StatusOK, "PUT", "/v1/agent-network", map[string]any{"https_proxy": "http://proxy.invalid:3128"}, nil)
	test := func(code int, body any, want, wantStatus string) {
		t.Helper()
		engine.mu.Lock()
		engine.testCode = &code
		engine.mu.Unlock()
		var got map[string]any
		expect(t, human, http.StatusOK, "POST", path+"/test", body, &got)
		raw, _ := json.Marshal(got)
		if got["result"] != want || len(got) > 5 || strings.Contains(string(raw), key) || strings.Contains(string(raw), "tested-model") {
			t.Errorf("exit code %d: %s, want %s", code, raw, want)
		}
		expect(t, human, http.StatusOK, "GET", path, nil, &provider)
		if provider.Status != wantStatus {
			t.Errorf("exit code %d: status %s, want %s", code, provider.Status, wantStatus)
		}
		if engine.testing() != nil {
			t.Errorf("exit code %d: the container is still there", code)
		}
	}
	test(0, nil, "ok", "ready")
	test(79, map[string]any{"model": "other"}, "unreachable", "ready")
	test(77, nil, "sign_in_rejected", "key_rejected")

	engine.mu.Lock()
	first, second := engine.tests[0], engine.tests[1]
	engine.mu.Unlock()
	if first.Image != seedWorkerImg || !slices.Equal(first.Cmd, []string{"--check"}) || len(first.HostConfig.Mounts) != 0 || first.Labels["dev.workfort.wi"] != "" {
		t.Errorf("container = %+v", first)
	}
	if first.files["/run/workfort/provider/api-key"] != key || !strings.Contains(first.files["/run/workfort/network/proxy.env"], "HTTPS_PROXY=http://proxy.invalid:3128\n") || len(first.files) != 2 {
		t.Errorf("%d files", len(first.files))
	}
	if !slices.Contains(first.Env, "ADJUTANT_NATIVE_MODEL=qwen") || !slices.Contains(second.Env, "ADJUTANT_NATIVE_MODEL=other") {
		t.Errorf("env = %v and %v", first.Env, second.Env)
	}
	if !slices.Contains(first.Env, "ADJUTANT_RUNTIME=adjutant-native") {
		t.Errorf("env = %v", first.Env)
	}
	for _, v := range first.Env {
		if !strings.HasPrefix(v, "ADJUTANT_") || strings.Contains(v, key) {
			t.Errorf("unexpected variable %s", v)
		}
	}

	// Work waits for the key until a test succeeds.
	expect(t, human, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "local", "name": "local",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{}}},
	}, &inst)
	expect(t, human, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "work"}, &item)
	moveItem(t, human, item.ID, "trn_df_start")
	eventually(t, "waiting for a key", func() bool {
		var w struct {
			State string `json:"state"`
		}
		expect(t, human, http.StatusOK, "GET", "/v1/items/"+item.ID+"/worker", nil, &w)
		return w.State == "waiting_for_provider"
	})
	test(0, nil, "ok", "ready")
	eventually(t, "the worker", engine.running)

	engine.mu.Lock()
	engine.noImage = true
	tests := len(engine.tests)
	engine.mu.Unlock()
	test(0, nil, "failed", "ready")
	engine.mu.Lock()
	if len(engine.tests) != tests {
		t.Error("a test started without its image")
	}
	engine.noImage, engine.testCode = false, nil // the next test hangs
	engine.mu.Unlock()

	done := make(chan struct{})
	go func() { defer close(done); _, _, _ = human.Do("POST", path+"/test", nil, nil) }()
	eventually(t, "a running test", func() bool { return engine.testing() != nil })
	expect(t, human, http.StatusConflict, "POST", path+"/test", nil, nil)
	env.Daemon.Restart(t) // kills the old one, which cannot clean up
	<-done
	eventually(t, "removal of the old test", func() bool { return engine.testing() == nil })
	if !engine.running() {
		t.Error("the worker was removed with the test")
	}
	test(82, nil, "timeout", "ready")

	// The daemon logs to stderr by default (--log-output=auto).
	logs := env.Daemon.Logs()
	if len(logs) == 0 {
		t.Fatal("the daemon logged nothing to stderr")
	}
	if bytes.Contains(logs, []byte(key)) || bytes.Contains(logs, []byte("tested-model")) {
		t.Error("the log reveals the key or the URL")
	}
}
