// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	keeperDir      = "/home/user/.local/state/workfort/auth-keeper"
	chatGPTProfile = `{"account":"openai-chatgpt","runtime":"native","provider":"openai","model":"gpt","credential_ref":"openai-chatgpt","settings":{"effort":"high"}}`
	chatGPTAnswer  = `{"agent_id":"agt","strategy":"drain","candidates":[` +
		`{"id":"or:gpt","credential_source":"secret","allot":{"account":"or"},"profile":{"runtime":"native","credential_ref":"or-key"}},` +
		`{"id":"bad:gpt","credential_source":"auth_share","allot":{"account":"bad"},"profile":{"runtime":"native","credential_ref":"../../etc"}},` +
		`{"id":"openai-chatgpt:gpt","credential_source":"auth_share","allot":{"provider":"openai","account":"openai-chatgpt","group":"plus"},"profile":` + chatGPTProfile + `}]}`
)

// TestLocalWorker_HiveAccount follows a ChatGPT account that was added in Hive:
// work waits for the sign-in, starts on the account, and waits again when the
// sign-in is rejected. Flow has no agent provider of its own.
func TestLocalWorker_HiveAccount(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	chat := harness.NewFakeSharkfin()
	chatURL, stopChat := chat.Start()
	defer stopChat()
	chatTarget, err := url.Parse(chatURL)
	if err != nil {
		t.Fatal(err)
	}
	peer := &peerStub{git: http.NotFoundHandler(), sharkfin: httputil.NewSingleHostReverseProxy(chatTarget), mints: map[string]string{}, candidates: chatGPTAnswer}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startLocalEngine(t)
	folder := keeperDir + "/openai-chatgpt"
	engine.setToken(folder, nil) // the keeper made the folder; nobody signed in
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+t.TempDir()),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-native-worker-image", seedWorkerImg,
			"--local-auth-keeper-dir", keeperDir, "--worker-liveness-interval=200ms"))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))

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
			State string `json:"state"`
		}
		expect(t, human, http.StatusOK, "GET", "/v1/items/"+item.ID+"/worker", nil, &w)
		return w.State
	}
	wantNotices := func(n int) {
		t.Helper()
		eventually(t, "a notice", func() bool { return len(chat.Messages()) >= n })
		if m := chat.Messages(); len(m) != n || !strings.Contains(m[n-1].Body, "account `openai-chatgpt` needs a sign-in") {
			t.Fatalf("messages = %+v, want %d, the last one about the sign-in", m, n)
		}
	}

	eventually(t, "waiting for the sign-in", func() bool { return workerState() == "waiting_for_sign_in" })
	wantNotices(1)
	if starts, _, _ := engine.state(); starts != 0 {
		t.Fatalf("%d starts without a sign-in", starts)
	}

	signedIn := time.Now()
	engine.setToken(folder, &signedIn)
	env.Daemon.Restart(t) // the wait is stored; a restart checks at once
	eventually(t, "the worker", func() bool { return workerState() == "running" })
	engine.mu.Lock()
	binds, workerEnv, image := engine.binds, engine.env, engine.image
	engine.mu.Unlock()
	if want := []engineMount{{Type: "bind", Source: folder, Target: "/run/workfort-auth/openai-chatgpt", ReadOnly: true}}; !slices.Equal(binds, want) {
		t.Errorf("bind mounts = %+v, want %+v", binds, want)
	}
	if !slices.Contains(workerEnv, "ADJUTANT_DISPATCH_PROFILE_JSON="+chatGPTProfile) || image != seedWorkerImg {
		t.Errorf("image %s, env %v", image, workerEnv)
	}
	principal := "local-worker-" + strings.ReplaceAll(item.ID, "_", "-")
	peer.mu.Lock()
	asked, runtime := slices.Clone(peer.asked), peer.mints["/hive/v1/api-keys"]
	peer.mu.Unlock()
	if len(asked) == 0 || slices.ContainsFunc(asked, func(a string) bool { return a != principal }) || runtime != "native" {
		t.Errorf("Hive was asked for %v, want %s; runtime %s", asked, principal, runtime)
	}
	_, _, workspace := engine.state()

	engine.exit(77)
	eventually(t, "waiting for a new sign-in", func() bool { return workerState() == "waiting_for_sign_in" && !engine.running() })
	wantNotices(2)
	env.Daemon.Restart(t) // the old token is still there
	eventually(t, "a check after the restart", func() bool {
		engine.mu.Lock()
		defer engine.mu.Unlock()
		return len(engine.checkBinds) == 1
	})
	if starts, _, volumes := engine.state(); starts != 1 || len(volumes) != len(workspace) || workerState() != "waiting_for_sign_in" {
		t.Fatalf("%d starts, volumes %v; want 1 and %v", starts, volumes, workspace)
	}
	renewed := time.Now().Add(time.Second)
	engine.setToken(folder, &renewed)
	env.Daemon.Restart(t)
	eventually(t, "the next worker", func() bool { return workerState() == "running" })
	if starts, _, volumes := engine.state(); starts != 2 || volumes["workfort-ws-"+item.ID] != workspace["workfort-ws-"+item.ID] {
		t.Errorf("%d starts, volumes %v; want 2 and the workspace of %v", starts, volumes, workspace)
	}
	if m := chat.Messages(); len(m) != 2 {
		t.Errorf("messages = %+v", m)
	}
}

func TestLocalAgents_HiveAccount(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	peer := &peerStub{git: http.NotFoundHandler(), sharkfin: http.NotFoundHandler(), mints: map[string]string{}, candidates: chatGPTAnswer}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startAgentEngine(t)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+t.TempDir()),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=", "--wake-controller=false",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-native-worker-image", "e2e-native-image", "--local-auth-keeper-dir", keeperDir))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))
	start := func(status int) (out runtimeAgentAnswer) {
		t.Helper()
		st, raw, err := human.Do("POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"onboarding","wake_spec":{}}`), nil)
		if err != nil || st != status {
			t.Fatalf("start: status=%d want %d body=%s err=%v", st, status, raw, err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if out := start(http.StatusUnprocessableEntity); out.Status != "not_wakeable" || !strings.Contains(out.Error, "needs a sign-in") {
		t.Fatalf("before the sign-in: %+v", out)
	}
	if engine.get("workfort-agent-onboarding") != nil {
		t.Fatal("a container was left behind")
	}
	now := time.Now()
	engine.mu.Lock()
	engine.tokens = map[string]*time.Time{keeperDir + "/openai-chatgpt": &now}
	engine.mu.Unlock()
	if out := start(http.StatusOK); out.Status != "started" {
		t.Fatalf("after the sign-in: %+v", out)
	}
	c := engine.get("workfort-agent-onboarding")
	want := engineMount{Type: "bind", Source: keeperDir + "/openai-chatgpt", Target: "/run/workfort-auth/openai-chatgpt", ReadOnly: true}
	if !c.running || c.Image != "e2e-native-image" || !slices.Contains(c.Host.Mounts, want) || !slices.Contains(c.Env, "ADJUTANT_DISPATCH_PROFILE_JSON="+chatGPTProfile) {
		t.Errorf("container = %+v", c)
	}
}

// TestLocalAgents_ChangesAccount moves an agent from a Claude account to a
// ChatGPT one. Its volume stays, and Flow removes the copy of the Claude
// sign-in, unless the agent had signed in by itself.
func TestLocalAgents_ChangesAccount(t *testing.T) {
	const (
		loginDir     = "/home/user/.local/state/workfort/login-keeper"
		claudeAnswer = `{"agent_id":"agt","strategy":"drain","candidates":[{"id":"claude:m","credential_source":"auth_share","allot":{"account":"claude"},` +
			`"profile":{"runtime":"adjutant-acp","harness":"claude-agent-acp","model":"m","credential_ref":"claude"}}]}`
		signIn, watch = "/state/claude/.credentials.json", "/state/sharkfin-watch.state"
	)
	for name, own := range map[string]bool{"keeper's sign-in": false, "own sign-in": true} {
		t.Run(name, func(t *testing.T) {
			jwks := harness.StartJWKSStub()
			defer jwks.Stop()
			peer := &peerStub{git: http.NotFoundHandler(), sharkfin: http.NotFoundHandler(), mints: map[string]string{}, candidates: claudeAnswer}
			peerSrv := httptest.NewServer(peer)
			defer peerSrv.Close()
			engine, sock := startAgentEngine(t)
			now := time.Now()
			engine.tokens = map[string]*time.Time{keeperDir + "/openai-chatgpt": &now, loginDir + "/claude": &now}
			if own {
				engine.data["workfort-agent-onboarding-runner"] = map[string]bool{signIn: true}
			}
			env := harness.NewEnv(t,
				harness.WithEnvDaemonEnv("XDG_STATE_HOME="+t.TempDir()),
				harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=", "--wake-controller=false",
					"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
					"--local-engine-socket", sock, "--local-native-worker-image", "e2e-native-image", "--local-worker-image", "e2e-acp-image",
					"--local-auth-keeper-dir", keeperDir, "--local-login-keeper-dir", loginDir))
			defer env.Cleanup(t)
			human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))
			start := func(image string) map[string]bool {
				t.Helper()
				var out runtimeAgentAnswer
				expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"onboarding","wake_spec":{}}`), &out)
				engine.mu.Lock()
				defer engine.mu.Unlock()
				c := engine.containers["workfort-agent-onboarding"]
				if out.Status != "started" || c == nil || !c.running || c.Image != image {
					t.Fatalf("start: %+v, container %+v", out, c)
				}
				return engine.state(c)
			}

			files := start("e2e-acp-image")
			engine.mu.Lock()
			files[signIn], files[watch] = true, true // the runner's
			delete(engine.containers, "workfort-agent-onboarding")
			engine.mu.Unlock()
			peer.mu.Lock()
			peer.candidates = chatGPTAnswer
			peer.mu.Unlock()
			files = start("e2e-native-image")
			engine.mu.Lock()
			defer engine.mu.Unlock()
			if files[signIn] != own || !files[watch] {
				t.Errorf("files = %v, want the sign-in: %v", files, own)
			}
		})
	}
}
