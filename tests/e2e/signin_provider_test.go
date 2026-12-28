// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const signInWorkerImg = "e2e-acp-worker"

// TestLocalWorker_SignInProvider covers a sign-in provider from its creation to
// its removal: its volume, work that waits for the sign-in, the test call, the
// worker's mounts, a rejected sign-in and the volume's removal.
func TestLocalWorker_SignInProvider(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	chat := harness.NewFakeSharkfin()
	chatURL, stopChat := chat.Start()
	defer stopChat()
	chatTarget, err := url.Parse(chatURL)
	if err != nil {
		t.Fatal(err)
	}
	peer := &peerStub{git: http.NotFoundHandler(), sharkfin: httputil.NewSingleHostReverseProxy(chatTarget), mints: map[string]string{}}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startLocalEngine(t)
	state := t.TempDir()
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+state),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-worker-image", signInWorkerImg, "--local-native-worker-image", seedWorkerImg,
			"--worker-liveness-interval=200ms"))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))

	type providerResp struct {
		ID         string `json:"id"`
		Status     string `json:"status"`
		VolumeName string `json:"volume_name"`
		HasSecret  bool   `json:"has_secret"`
	}
	var provider providerResp
	expect(t, human, http.StatusUnprocessableEntity, "POST", "/v1/agent-providers", map[string]any{
		"name": "claude", "kind": "claude", "model": "opus", "secret": "sk-e2e-not-for-sign-in",
	}, nil)
	expect(t, human, http.StatusCreated, "POST", "/v1/agent-providers", map[string]any{"name": "claude", "kind": "claude", "model": "opus"}, &provider)
	volume := "workfort-signin-" + provider.ID
	if provider.Status != "sign_in_required" || provider.VolumeName != volume || provider.HasSecret {
		t.Fatalf("new provider = %+v", provider)
	}
	path := "/v1/agent-providers/" + provider.ID
	engine.mu.Lock()
	_, created := engine.volumes[volume]
	inits, initLive := slices.Clone(engine.inits), engine.initLive
	engine.mu.Unlock()
	if !created || initLive || !slices.Equal(inits, []string{"/state/claude/:1000"}) {
		t.Fatalf("volume created %v, init container left %v, owned %v", created, initLive, inits)
	}

	// Work waits for the sign-in.
	var inst, item struct {
		ID string `json:"id"`
	}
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
	eventually(t, "waiting for a sign-in", func() bool { return workerState() == "waiting_for_sign_in sign_in_required" })
	eventually(t, "a notice", func() bool { return len(chat.Messages()) > 0 })
	if m := chat.Messages(); !strings.Contains(m[0].Body, "needs a sign-in") || !strings.Contains(m[0].Body, "flow providers signed-in") {
		t.Errorf("notice = %q", m[0].Body)
	}

	// A test before the sign-in mounts only the sign-in volume.
	providerTest := func(code int, want, wantStatus string) *providerTestContainer {
		t.Helper()
		engine.mu.Lock()
		engine.testCode = &code
		engine.mu.Unlock()
		var got map[string]any
		expect(t, human, http.StatusOK, "POST", path+"/test", nil, &got)
		if got["result"] != want {
			t.Errorf("exit code %d: %v, want %s", code, got, want)
		}
		expect(t, human, http.StatusOK, "GET", path, nil, &provider)
		if provider.Status != wantStatus {
			t.Errorf("exit code %d: status %s, want %s", code, provider.Status, wantStatus)
		}
		engine.mu.Lock()
		defer engine.mu.Unlock()
		return engine.tests[len(engine.tests)-1]
	}
	c := providerTest(77, "sign_in_rejected", "sign_in_required")
	if c.Image != signInWorkerImg || !slices.Contains(c.Env, "ADJUTANT_RUNTIME=adjutant-acp") || !slices.Contains(c.Env, "ADJUTANT_ACP_MODE=claude") || !slices.Contains(c.Env, "ANTHROPIC_MODEL=opus") || len(c.HostConfig.Mounts) != 2 {
		t.Errorf("test container = %+v", c)
	}

	expect(t, human, http.StatusOK, "POST", path+"/signed-in", nil, &provider)
	if provider.Status != "ready" {
		t.Fatalf("signed in = %+v", provider)
	}
	eventually(t, "the worker", func() bool { return workerState() == "running ready" })
	session := "workfort-session-" + item.ID
	engine.mu.Lock()
	image, workerEnv, mounts, owned := engine.image, engine.env, slices.Clone(engine.mounts), engine.owned
	engine.mu.Unlock()
	if image != signInWorkerImg {
		t.Errorf("image = %s", image)
	}
	for _, want := range []string{"ADJUTANT_RUNTIME=adjutant-acp", "ADJUTANT_ACP_MODE=claude", "ANTHROPIC_MODEL=opus", "ADJUTANT_LOCAL_MODE=true"} {
		if !slices.Contains(workerEnv, want) {
			t.Errorf("env lacks %s: %v", want, workerEnv)
		}
	}
	for _, want := range []string{volume + ":/state/claude", session + "-projects:/state/claude/projects", session + "-sessions:/state/claude/sessions",
		session + "-session-env:/state/claude/session-env", session + "-shell-snapshots:/state/claude/shell-snapshots"} {
		if !slices.Contains(mounts, want) {
			t.Errorf("mounts lack %s: %v", want, mounts)
		}
	}
	if owned["/state/claude/"] != 1000 || owned["/state/claude/projects/"] != 1000 {
		t.Errorf("owned = %v", owned)
	}
	peer.mu.Lock()
	if runtime := peer.mints["/hive/v1/api-keys"]; runtime != "acp" {
		t.Errorf("Hive key minted for runtime %q, want acp", runtime)
	}
	peer.mu.Unlock()

	// Removal is refused while a worker uses the volume.
	expect(t, human, http.StatusConflict, "DELETE", path, nil, nil)

	// The rejected sign-in: the item waits again in its workspace, without its
	// session volumes.
	engine.exit(77)
	eventually(t, "waiting for a new sign-in", func() bool { return workerState() == "waiting_for_sign_in sign_in_required" })
	eventually(t, "removal of the session volumes", func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		_, kept := engine.volumes["workfort-ws-"+item.ID]
		_, sessions := engine.volumes[session+"-projects"]
		return !engine.started && kept && !sessions
	})
	expect(t, human, http.StatusOK, "POST", path+"/signed-in", nil, &provider)
	eventually(t, "the next worker", func() bool { return workerState() == "running ready" })
	if starts, _, _ := engine.state(); starts != 2 {
		t.Errorf("%d starts, want 2", starts)
	}

	// A test while it is signed in gets session volumes of its own, which go
	// with it.
	c = providerTest(0, "ok", "ready")
	if len(c.HostConfig.Mounts) != 6 {
		t.Errorf("test mounts = %v", c.HostConfig.Mounts)
	}
	eventually(t, "removal of the test's volumes", func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		for name := range engine.volumes {
			if strings.HasPrefix(name, "workfort-provider-test-") {
				return false
			}
		}
		return true
	})

	// Once no worker uses it, the provider goes, and its volume with it.
	engine.exit(1)
	eventually(t, "the worker's removal", func() bool { return !engine.running() })
	eventually(t, "the provider's removal", func() bool {
		st, _, err := human.Do("DELETE", path, nil, nil)
		return err == nil && st == http.StatusNoContent
	})
	engine.mu.Lock()
	_, left := engine.volumes[volume]
	engine.mu.Unlock()
	if left {
		t.Error("the sign-in volume is left")
	}
}
