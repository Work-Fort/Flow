// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// agentEngine is the part of the Docker Engine API that persistent agent
// containers need: containers are found by name, ID or label.
type agentEngine struct {
	mu         sync.Mutex
	containers map[string]*agentContainer // by name
	volumes    map[string]map[string]string
	next       int
}

type agentContainer struct {
	ID     string
	Image  string
	Env    []string
	Labels map[string]string
	Host   struct {
		Mounts        []struct{ Source, Target string }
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
	e := &agentEngine{containers: map[string]*agentContainer{}, volumes: map[string]map[string]string{}}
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
		reply(http.StatusOK, map[string]any{"Config": map[string]string{"User": "1000:1000"}})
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
		labels, ok := e.volumes[strings.TrimPrefix(path, "/volumes/")]
		if !ok {
			notFound()
			return
		}
		reply(http.StatusOK, map[string]any{"Labels": labels})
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
		reply(http.StatusOK, map[string]any{"Id": c.ID, "Config": map[string]any{"Labels": c.Labels},
			"State": map[string]any{"Running": c.running, "Status": map[bool]string{true: "running", false: "exited"}[c.running]}})
	case len(parts) == 2 && parts[1] == "archive":
		c := e.find(parts[0])
		if c == nil {
			notFound()
			return
		}
		for tr := tar.NewReader(r.Body); ; {
			h, err := tr.Next()
			if err != nil {
				break
			}
			if data, _ := io.ReadAll(tr); h.Typeflag == tar.TypeReg {
				c.files["/"+h.Name] = string(data)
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
		c.running = true
		c.starts++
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
		`{"runs_as":"hive"}`:            "runs_as",
		`{"state_drive":"hive-data"}`:   "hive-data",
		`{"secrets_drive":"hive-data"}`: "hive-data",
		`{"shares":["hive-data"]}`:      "hive-data",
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
	if mounts["/workspace"] != "workfort-agent-onboarding-state" {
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
	for range 2 {
		var stopped runtimeAgentAnswer
		expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/onboarding/stop", json.RawMessage(`{"agent_id":"onboarding"}`), &stopped)
		if stopped.Status != "stopped" {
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
	var stopped runtimeAgentAnswer
	expect(t, human, http.StatusOK, "POST", "/v1/runtime/agents/nobody/stop", json.RawMessage(`{"agent_id":"nobody"}`), &stopped)

	// Mismatched agent IDs and callers without the capability are refused.
	expect(t, human, http.StatusBadRequest, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"other"}`), nil)
	other := harness.NewClient(env.Daemon.BaseURL(), jwks.SignJWTForAudience("sub-3", "local-worker-x", "workfort-local", nil))
	expect(t, other, http.StatusForbidden, "POST", "/v1/runtime/agents/onboarding/start", json.RawMessage(`{"agent_id":"onboarding"}`), nil)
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
