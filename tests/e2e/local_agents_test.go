// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"archive/tar"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// agentEngine is the part of the Docker Engine API that persistent agent
// containers need: containers are found by name, ID or label.
type agentEngine struct {
	mu         sync.Mutex
	containers map[string]*agentContainer // by name
	volumes    map[string]map[string]string
	next       int
	tokens     map[string]*time.Time // as in localEngine
	// data are the files at /state of a container without other mounts in it,
	// by volume and path.
	data map[string]map[string]bool
	// imageID is what every image name stands for.
	imageID string
}

// state returns the files at /state in c.
func (e *agentEngine) state(c *agentContainer) map[string]bool {
	for _, m := range c.Host.Mounts {
		if m.Target == "/state" {
			if e.data[m.Source] == nil {
				e.data[m.Source] = map[string]bool{}
			}
			return e.data[m.Source]
		}
	}
	return map[string]bool{}
}

type agentContainer struct {
	ID     string
	Image  string
	Env    []string
	Labels map[string]string

	Entrypoint, Cmd []string

	Host struct {
		Mounts        []engineMount
		RestartPolicy struct{ Name string }
	} `json:"HostConfig"`
	files   map[string]string
	running bool
	starts  int
}

func startAgentEngine(t *testing.T) (*agentEngine, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "eng") // socket paths must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "e.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	e := &agentEngine{containers: map[string]*agentContainer{}, volumes: map[string]map[string]string{}, data: map[string]map[string]bool{}}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: e}}
	srv.Start()
	t.Cleanup(srv.Close)
	return e, sock
}

func (e *agentEngine) find(ref string) *agentContainer {
	if c := e.containers[ref]; c != nil {
		return c
	}
	for _, c := range e.containers {
		if c.ID == ref {
			return c
		}
	}
	return nil
}

func (e *agentEngine) get(name string) *agentContainer {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.containers[name]
}

func (e *agentEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() { reply(http.StatusNotFound, map[string]string{"message": "no such object"}) }
	path := r.URL.Path
	parts := strings.Split(strings.TrimPrefix(path, "/containers/"), "/")
	switch {
	case path == "/_ping":
		reply(http.StatusOK, "OK")
	case strings.HasPrefix(path, "/images/"):
		reply(http.StatusOK, map[string]any{"Id": e.imageID, "Config": map[string]string{"User": "1000:1000"}})
	case path == "/volumes/create":
		var b struct {
			Name   string
			Labels map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if _, ok := e.volumes[b.Name]; !ok {
			e.volumes[b.Name] = b.Labels
		}
		reply(http.StatusCreated, map[string]any{})
	case strings.HasPrefix(path, "/volumes/") && r.Method == http.MethodGet:
		name := strings.TrimPrefix(path, "/volumes/")
		labels, ok := e.volumes[name]
		if !ok {
			notFound()
			return
		}
		reply(http.StatusOK, map[string]any{"Name": name, "Labels": labels})
	case path == "/containers/json":
		var f struct{ Label []string }
		_ = json.Unmarshal([]byte(r.URL.Query().Get("filters")), &f)
		list := []map[string]any{}
		for _, c := range e.containers {
			match := c.running || r.URL.Query().Get("all") == "1"
			for _, l := range f.Label {
				k, v, hasValue := strings.Cut(l, "=")
				got, ok := c.Labels[k]
				match = match && ok && (!hasValue || got == v)
			}
			if match {
				list = append(list, map[string]any{"Id": c.ID, "Labels": c.Labels})
			}
		}
		reply(http.StatusOK, list)
	case path == "/containers/create":
		name := r.URL.Query().Get("name")
		if e.containers[name] != nil {
			reply(http.StatusConflict, map[string]string{"message": "name in use"})
			return
		}
		e.next++
		c := &agentContainer{ID: fmt.Sprintf("aid%d", e.next), files: map[string]string{}}
		_ = json.NewDecoder(r.Body).Decode(c)
		e.containers[name] = c
		reply(http.StatusCreated, map[string]string{"Id": c.ID})
	case len(parts) == 2 && parts[1] == "json" && r.Method == http.MethodGet:
		c := e.find(parts[0])
		if c == nil {
			notFound()
			return
		}
		mounts := []map[string]string{}
		for _, m := range c.Host.Mounts {
			mounts = append(mounts, map[string]string{"Name": m.Source, "Destination": m.Target})
		}
		reply(http.StatusOK, map[string]any{"Id": c.ID, "Mounts": mounts, "Config": map[string]any{"Labels": c.Labels},
			"State": map[string]any{"Running": c.running, "Status": map[bool]string{true: "running", false: "exited"}[c.running]}})
	case len(parts) == 2 && parts[1] == "archive":
		c := e.find(parts[0])
		if c == nil {
			notFound()
			return
		}
		if r.Method == http.MethodHead {
			if e.state(c)[r.URL.Query().Get("path")] {
				w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString([]byte(`{"size":1}`)))
				return
			}
			replyTokenStat(w, r, c.Host.Mounts, e.tokens)
			return
		}
		for tr := tar.NewReader(r.Body); ; {
			h, err := tr.Next()
			if err != nil {
				break
			}
			if data, _ := io.ReadAll(tr); h.Typeflag == tar.TypeReg {
				c.files["/"+h.Name] = string(data)
				if strings.HasPrefix(h.Name, "state/") {
					e.state(c)["/"+h.Name] = true
				}
			}
		}
		reply(http.StatusOK, map[string]any{})
	case len(parts) == 2 && parts[1] == "start":
		c := e.find(parts[0])
		if c == nil {
			notFound()
			return
		}
		if c.running {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		c.starts++
		if c.running = !slices.Equal(c.Entrypoint, []string{"rm"}); !c.running {
			for _, file := range c.Cmd {
				delete(e.state(c), file)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[1] == "wait":
		reply(http.StatusOK, map[string]int{"StatusCode": 0})
	case len(parts) == 1 && r.Method == http.MethodDelete:
		for name, c := range e.containers {
			if name == parts[0] || c.ID == parts[0] {
				delete(e.containers, name)
			}
		}
		w.WriteHeader(http.StatusNoContent)
	case len(parts) == 2 && parts[1] == "stop":
		c := e.find(parts[0])
		if c == nil {
			notFound()
			return
		}
		if !c.running {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		c.running = false
		w.WriteHeader(http.StatusNoContent)
	default:
		notFound()
	}
}

type runtimeAgentAnswer struct {
	Status      string `json:"status"`
	AgentID     string `json:"agent_id"`
	ContainerID string `json:"container_id"`
	Error       string `json:"error"`
	WasRunning  *bool  `json:"was_running"`
}

// TestLocalAgents_StartAndStop starts a persistent agent through the runtime
// API that Hive's wake calls in local mode: a spec creates the container, later
// starts reuse it, and stop keeps it.
func TestLocalAgents_StartAndStop(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	peer := &peerStub{git: http.NotFoundHandler(), sharkfin: http.NotFoundHandler(), mints: map[string]string{}}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startAgentEngine(t)
	creds := filepath.Join(t.TempDir(), "creds.json")
	if err := os.WriteFile(creds, []byte(`{"model":"key"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+t.TempDir()),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=", "--wake-controller=false",
			"--worker-runtime=local", "--seed-file", writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL),
			"--local-engine-socket", sock, "--local-worker-image", "e2e-agent-image", "--local-model-credentials-file", creds))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))
	start := func(status int, id, body string) runtimeAgentAnswer {
		t.Helper()
		var out runtimeAgentAnswer
		st, raw, err := human.Do("POST", "/v1/runtime/agents/"+id+"/start", json.RawMessage(body), nil)
		if err != nil || st != status {
			t.Fatalf("start %s: status=%d want %d body=%s err=%v", id, st, status, raw, err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("start %s: %v (%s)", id, err, raw)
		}
		return out
	}

	// Without container and spec the agent cannot be woken.
	if out := start(http.StatusUnprocessableEntity, "onboarding", `{"agent_id":"onboarding","wake_spec":null}`); out.Status != "not_wakeable" || out.Error != "no wake spec" {
		t.Fatalf("no spec: %+v", out)
	}
	if engine.get("workfort-agent-onboarding") != nil {
		t.Fatal("created without a spec")
	}

	// Nor with a spec that reaches for another identity or someone else's
	// volume; no key is listed, revoked or minted for it.
	engine.mu.Lock()
	engine.volumes["hive-data"] = map[string]string{"dev.workfort.local": "1"}
	engine.mu.Unlock()
	peer.mu.Lock()
	keyCalls := peer.keyCalls
	peer.mu.Unlock()
	for spec, want := range map[string]string{
		`{"runs_as":"hive"}`:                                         "runs_as",
		`{"state_drive":"hive-data"}`:                                "hive-data",
		`{"secrets_drive":"hive-data"}`:                              "hive-data",
		`{"shares":["hive-data"]}`:                                   "hive-data",
		`{"shares":["workfort-agent-other-runner-private"]}`:         "workfort-agent-other-runner-private",
		`{"state_drive":"workfort-agent-onboarding-runner-private"}`: "workfort-agent-onboarding-runner-private",
		`{"shares":["workfort-agent-other-runner"]}`:                 "workfort-agent-other-runner",
		`{"state_drive":"workfort-agent-other-runner"}`:              "workfort-agent-other-runner",
		`{"secrets_drive":"workfort-agent-onboarding-runner"}`:       "workfort-agent-onboarding-runner",
	} {
		if out := start(http.StatusUnprocessableEntity, "onboarding", `{"agent_id":"onboarding","wake_spec":`+spec+`}`); out.Status != "not_wakeable" || !strings.Contains(out.Error, want) {
			t.Errorf("%s: %+v", spec, out)
		}
	}
	peer.mu.Lock()
	if peer.keyCalls != keyCalls {
		t.Errorf("refused specs made %d key requests", peer.keyCalls-keyCalls)
	}
	peer.mu.Unlock()
	if engine.get("workfort-agent-onboarding") != nil {
		t.Fatal("created from a refused spec")
	}

	out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{"cores":1,"memory_gib":2,
		"env":{"ROLE":"onboarding","HIVE_URL":"http://evil","http_proxy":"http://evil"},"node_url":"http://nexus","future_field":true}}`)
	if out.Status != "started" || out.AgentID != "onboarding" || out.ContainerID == "" {
		t.Fatalf("create: %+v", out)
	}
	c := engine.get("workfort-agent-onboarding")
	if c == nil || !c.running || c.Image != "e2e-agent-image" || c.Labels["dev.workfort.agent"] != "onboarding" || c.Labels["dev.workfort.wi"] != "" {
		t.Fatalf("container = %+v", c)
	}
	if c.Host.RestartPolicy.Name != "unless-stopped" {
		t.Errorf("restart policy = %q", c.Host.RestartPolicy.Name)
	}
	envOf := strings.Join(c.Env, "\n")
	if !strings.Contains(envOf, "ROLE=onboarding") || strings.Contains(envOf, "evil") || !strings.Contains(envOf, "HIVE_TOKEN_FILE=/run/workfort/keys/hive") {
		t.Errorf("env = %v", c.Env)
	}
	mounts := map[string]string{}
	for _, m := range c.Host.Mounts {
		mounts[m.Target] = m.Source
	}
	if mounts["/workspace"] != "workfort-agent-onboarding-state" || mounts["/state"] != "workfort-agent-onboarding-runner" ||
		mounts["/var/lib/adjutant/state"] != "workfort-agent-onboarding-runner-private" {
		t.Errorf("mounts = %v", mounts)
	}
	if c.files["/run/workfort/keys/hive"] != "peer-worker-key" || c.files["/run/workfort/model/credentials"] != `{"model":"key"}` {
		t.Errorf("files = %v", c.files)
	}
	peer.mu.Lock()
	_, minted := peer.mints["/hive/v1/api-keys"]
	peer.mu.Unlock()
	if !minted {
		t.Error("no Hive key minted")
	}

	// Running: already_running, even with another spec.
	if out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{"cores":4}}`); out.Status != "already_running" {
		t.Fatalf("running: %+v", out)
	}

	// Stop keeps the container; stopping again is fine; the next start reuses it.
	for _, wasRunning := range []bool{true, false} {
		var stopped runtimeAgentAnswer
		expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/stop", json.RawMessage(`{"agent_id":"onboarding"}`), &stopped)
		if stopped.Status != "stopped" || stopped.WasRunning == nil || *stopped.WasRunning != wasRunning {
			t.Fatalf("stop: %+v", stopped)
		}
	}
	if c := engine.get("workfort-agent-onboarding"); c == nil || c.running {
		t.Fatalf("after stop: %+v", c)
	}
	if out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":null}`); out.Status != "started" || out.ContainerID != c.ID {
		t.Fatalf("restart: %+v", out)
	}
	if c.starts != 2 {
		t.Errorf("starts = %d", c.starts)
	}
	// Removed and created again, the agent has the same runner data.
	engine.mu.Lock()
	engine.state(c)["/state/sharkfin-watch.state"] = true
	delete(engine.containers, "workfort-agent-onboarding")
	engine.mu.Unlock()
	if out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{}}`); out.Status != "started" || out.ContainerID == c.ID {
		t.Fatalf("recreate: %+v", out)
	}
	engine.mu.Lock()
	if again := engine.containers["workfort-agent-onboarding"]; !engine.state(again)["/state/sharkfin-watch.state"] {
		t.Errorf("runner data lost: mounts %v", again.Host.Mounts)
	}
	engine.mu.Unlock()

	// After an update, the same image name stands for another image. The running
	// agent stays; stopped and started, it is on the new image with its data.
	stop := func() {
		t.Helper()
		expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/stop", json.RawMessage(`{"agent_id":"onboarding"}`), nil)
	}
	before := engine.get("workfort-agent-onboarding")
	engine.mu.Lock()
	engine.imageID = "sha256:updated"
	engine.mu.Unlock()
	if out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{}}`); out.Status != "already_running" || out.ContainerID != before.ID {
		t.Fatalf("running after an update: %+v", out)
	}
	stop()
	updated := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{}}`)
	if updated.Status != "started" || updated.ContainerID == before.ID {
		t.Fatalf("after an update: %+v", updated)
	}
	engine.mu.Lock()
	if c := engine.containers["workfort-agent-onboarding"]; !engine.state(c)["/state/sharkfin-watch.state"] {
		t.Error("runner data lost in the update")
	}
	engine.mu.Unlock()
	stop()
	if out := start(http.StatusOK, "onboarding", `{"agent_id":"onboarding","wake_spec":{}}`); out.ContainerID != updated.ContainerID {
		t.Errorf("replaced without a change: %+v", out)
	}

	var stopped runtimeAgentAnswer
	expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/nobody/stop", json.RawMessage(`{"agent_id":"nobody"}`), &stopped)

	// Mismatched agent IDs and callers without the capability are refused.
	expect(t, human, http.StatusBadRequest, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"other"}`), nil)
	other := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience("sub-3", "local-worker-x", "workfort-local", nil))
	expect(t, other, http.StatusForbidden, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"onboarding"}`), nil)
}

// TestLocalAgents_SeededAgentRuntimeKey gives Hive a key through the seed. The
// key may start and stop agents and do nothing else. A seeded identity with a
// role from the future is skipped.
func TestLocalAgents_SeededAgentRuntimeKey(t *testing.T) {
	jwks := harness.StartJWKSStub()
	defer jwks.Stop()
	peer := &peerStub{git: http.NotFoundHandler(), sharkfin: http.NotFoundHandler(), mints: map[string]string{}}
	peerSrv := httptest.NewServer(peer)
	defer peerSrv.Close()
	engine, sock := startAgentEngine(t)
	creds := filepath.Join(t.TempDir(), "creds.json")
	if err := os.WriteFile(creds, []byte(`{"model":"key"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	hiveKey, futureKey := "flk_"+strings.Repeat("a1", 32), "flk_"+strings.Repeat("b2", 32)
	seed := writeLocalSeed(t, "http://"+jwks.Addr, peerSrv.URL,
		map[string]any{"username": "newer", "type": "service", "role": "from-the-future", "keys": []string{futureKey}},
		map[string]any{"username": "hive", "type": "service", "role": "agent-runtime", "keys": []string{hiveKey}})
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("XDG_STATE_HOME="+t.TempDir()),
		harness.WithEnvExtraArgs("--oidc-issuer=", "--oidc-client-id=", "--pylon-url=", "--wake-controller=false",
			"--worker-runtime=local", "--seed-file", seed,
			"--local-engine-socket", sock, "--local-worker-image", "e2e-agent-image", "--local-model-credentials-file", creds))
	defer env.Cleanup(t)
	human := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience(seedHumanSub, "localuser", "workfort-local", nil))
	hive := harness.NewClient(env.Daemon.BaseURL(), hiveKey)

	var out runtimeAgentAnswer
	expect(t, hive, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"onboarding","wake_spec":{}}`), &out)
	if c := engine.get("workfort-agent-onboarding"); out.Status != "started" || c == nil || !c.running {
		t.Fatalf("start: %+v, container %+v", out, c)
	}
	expect(t, hive, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/stop", json.RawMessage(`{"agent_id":"onboarding"}`), &out)
	if c := engine.get("workfort-agent-onboarding"); out.Status != "stopped" || c == nil || c.running {
		t.Fatalf("stop: %+v, container %+v", out, c)
	}

	var project, inst, item struct {
		ID string `json:"id"`
	}
	expect(t, human, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "app", "channel_name": "app"}, &project)
	expect(t, human, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "local", "name": "local", "project_id": project.ID,
	}, &inst)
	expect(t, human, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "x"}, &item)
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/projects/" + project.ID, nil},
		{"POST", "/v1/projects", map[string]any{"name": "other", "channel_name": "other"}},
		{"GET", "/v1/instances/" + inst.ID + "/items", nil},
		{"POST", "/v1/instances/" + inst.ID + "/items", map[string]any{"title": "y"}},
		{"GET", "/v1/items/" + item.ID, nil},
		{"PATCH", "/v1/items/" + item.ID, map[string]any{"title": "y"}},
		{"GET", "/v1/policy", nil},
		{"POST", "/v1/policy/groups/g/members", map[string]any{"principals": []string{"x"}}},
		{"POST", "/v1/policy/rules", map[string]any{"project": "*", "principals": []string{"hive"}, "capabilities": []string{"*"}}},
		{"GET", "/v1/agent-providers", nil},
		{"POST", "/v1/agent-providers", map[string]any{"name": "x"}},
		{"GET", "/v1/keys", nil},
		{"POST", "/v1/keys", map[string]any{"name": "k", "principal": "hive"}},
	} {
		expect(t, hive, http.StatusForbidden, c.method, c.path, c.body, nil)
	}

	// The skipped identity has no key.
	expect(t, harness.NewClient(env.Daemon.BaseURL(), futureKey), http.StatusUnauthorized,
		"POST", "/v1/runtime/agents/onboarding/stop", json.RawMessage(`{"agent_id":"onboarding"}`), nil)
	logs := string(env.Daemon.Logs())
	if !strings.Contains(logs, "identities[0].role") {
		t.Error("the skipped identity was not logged")
	}
	if strings.Contains(logs, hiveKey[4:]) || strings.Contains(logs, futureKey[4:]) {
		t.Error("the log reveals a key")
	}
}

// TestLocalAgents_ClusterMode checks that the runtime API does not exist
// outside local mode.
func TestLocalAgents_ClusterMode(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("svc-hive", "hive", "Hive", "service"))
	expect(t, c, http.StatusNotFound, "POST", "/v1/runtime/agents/a1/start", json.RawMessage(`{"agent_id":"a1","wake_spec":{}}`), nil)
	expect(t, c, http.StatusNotFound, "POST", "/v1/runtime/agents/a1/stop", json.RawMessage(`{"agent_id":"a1"}`), nil)
}
