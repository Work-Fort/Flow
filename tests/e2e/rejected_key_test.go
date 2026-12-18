// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestLocalWorker_RejectedKey checks that work waits for a new key when its
// provider rejects the old one, and then continues in the same workspace. The
// next worker crashes. Both exits are reported during the spawn grace.
func TestLocalWorker_RejectedKey(t *testing.T) {
	const badKey, goodKey = "sk-e2e-rejected-key", "sk-e2e-replaced-key"
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	chat := harness.NewFakeSharkfin()
	chatURL, stopChat := chat.Start()
	defer stopChat()
	chatTarget, err := url.Parse(chatURL)
	if err != nil {
		t.Fatal(err)
	}
	peerSrv := httptest.NewServer(&peerStub{git: http.NotFoundHandler(), sharkfin: httputil.NewSingleHostReverseProxy(chatTarget), mints: map[string]string{}})
	defer peerSrv.Close()
	engine, sock := startLocalEngine(t)
	state := t.TempDir()
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-native-worker-image", seedWorkerImg,
			"--worker-liveness-interval=200ms")) // and the default spawn grace
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))

	var inst, item, provider struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	expect(t, human, http.StatusCreated, "POST", "/v1/agent-providers", map[string]any{
		"name": "e2e", "kind": "openai_compatible", "model": "qwen", "base_url": "http://localhost:11434/v1", "secret": badKey,
	}, &provider)
	if provider.Status != "ready" {
		t.Errorf("new provider = %+v", provider)
	}
	providerPath := "/v1/agent-providers/" + provider.ID
	expect(t, human, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "local", "name": "local",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{}}},
	}, &inst)
	expect(t, human, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "work"}, &item)
	moveItem(t, human, item.ID, "trn_df_start")
	workerState := func() string {
		var w struct {
			State    string `json:"state"`
			Provider struct {
				Status string `json:"status"`
			} `json:"agent_provider"`
		}
		expect(t, human, http.StatusOK, "GET", "/v1/items/"+item.ID+"/worker", nil, &w)
		return w.State + " " + w.Provider.Status
	}
	eventually(t, "the first worker", func() bool { return workerState() == "running ready" })
	_, _, workspace := engine.state()
	if len(workspace) != 1 {
		t.Fatalf("volumes = %v", workspace)
	}

	engine.exit(77)
	eventually(t, "waiting for a new key", func() bool { return workerState() == "waiting_for_provider key_rejected" })
	eventually(t, "removal of the old worker", func() bool { return !engine.running() })
	eventually(t, "a notice", func() bool { return len(chat.Messages()) > 0 })

	env.Daemon.Restart(t)
	expect(t, human, http.StatusOK, "PATCH", providerPath, map[string]any{"name": "renamed"}, nil)
	expect(t, human, http.StatusOK, "GET", providerPath, nil, &provider)
	if s := workerState(); provider.Status != "key_rejected" || s != "waiting_for_provider key_rejected" {
		t.Fatalf("after a restart: provider %s, worker %s", provider.Status, s)
	}
	if starts, _, volumes := engine.state(); starts != 1 || !maps.Equal(volumes, workspace) {
		t.Fatalf("%d starts, volumes %v; want 1 and %v", starts, volumes, workspace)
	}

	expect(t, human, http.StatusOK, "PATCH", providerPath, map[string]any{"secret": goodKey}, &provider)
	if provider.Status != "ready" {
		t.Errorf("provider with a new key = %+v", provider)
	}
	eventually(t, "the next worker", func() bool { return workerState() == "running ready" })
	if starts, key, volumes := engine.state(); starts != 2 || key != goodKey || !maps.Equal(volumes, workspace) {
		t.Errorf("%d starts, new key: %v, volumes %v; want the workspace %v", starts, key == goodKey, volumes, workspace)
	}
	if m := chat.Messages(); len(m) != 1 || !strings.Contains(m[0].Body, `"e2e" rejected its API key`) {
		t.Errorf("messages = %+v, want one about the key", m)
	}

	engine.exit(1)
	eventually(t, "the crash", func() bool { return workerState() == "exited ready" })
	eventually(t, "the crash notice", func() bool { return len(chat.Messages()) > 1 })
	time.Sleep(time.Second) // a few more sweeps
	if m := chat.Messages(); len(m) != 2 || !strings.Contains(m[1].Body, "exit code 1)") {
		t.Errorf("messages = %+v, want one more about the crash", m)
	}
	if starts, _, _ := engine.state(); starts != 2 {
		t.Errorf("%d starts after the crash, want 2", starts)
	}

	// The daemon logs to stderr by default (--log-output=auto).
	logs := env.Daemon.Logs()
	if len(logs) == 0 {
		t.Fatal("the daemon logged nothing to stderr")
	}
	for _, key := range []string{badKey, goodKey} {
		if bytes.Contains(logs, []byte(key)) {
			t.Error("the log reveals a key")
		}
	}
}
