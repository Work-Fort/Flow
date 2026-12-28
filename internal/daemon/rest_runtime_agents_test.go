// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const runtimeAgentsPolicy = `{"flow": [
	{"project": "*", "principals": ["group:service-hive"], "capabilities": ["runtime:agents:write"]},
	{"project": "*", "principals": ["manager"], "capabilities": ["provider:manage"]}
]}`

// agentRuntimeLauncher is a stub launcher that runs persistent agents.
type agentRuntimeLauncher struct {
	*stub.Driver
	running map[string]bool
	created []domain.AgentContainerSpec
	stopped []string
	result  *domain.WakeAgentResult // answer of CreateAgent, if set
}

func (l *agentRuntimeLauncher) AgentContainerState(_ context.Context, agentID string) (domain.AgentContainerState, error) {
	running, ok := l.running[agentID]
	switch {
	case !ok:
		return domain.AgentContainerNone, nil
	case running:
		return domain.AgentContainerRunning, nil
	}
	return domain.AgentContainerStopped, nil
}

func (l *agentRuntimeLauncher) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	running, ok := l.running[req.AgentID]
	switch {
	case !ok:
		return domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: req.AgentID}, nil
	case running:
		return domain.WakeAgentResult{Status: domain.WakeStatusAlreadyRunning, AgentID: req.AgentID, NexusVMID: "cid-" + req.AgentID}, nil
	}
	l.running[req.AgentID] = true
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: req.AgentID, NexusVMID: "cid-" + req.AgentID}, nil
}

func (l *agentRuntimeLauncher) CreateAgent(_ context.Context, spec domain.AgentContainerSpec) (domain.WakeAgentResult, error) {
	l.created = append(l.created, spec)
	if l.result != nil {
		return *l.result, nil
	}
	l.running[spec.AgentID] = true
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: spec.AgentID, NexusVMID: "cid-" + spec.AgentID}, nil
}

func (l *agentRuntimeLauncher) StopAgent(_ context.Context, id string) (bool, error) {
	l.stopped = append(l.stopped, id)
	was, ok := l.running[id]
	if ok {
		l.running[id] = false
	}
	return was, nil
}

type runtimeAgentsEnv struct {
	t   *testing.T
	mux *http.ServeMux
}

func newRuntimeAgentsEnv(t *testing.T, launcher domain.WorkerLauncher, local bool) *runtimeAgentsEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(runtimeAgentsPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)
	defaults := workflow.WorkerDefaults{Image: "acp"}
	if local {
		defaults.AgentProviders = &workflow.AgentProviderConfig{CredentialsFile: true}
	}
	svc := workflow.New(store, nil, evaluators.New()).WithWorkers(launcher, defaults)
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("test", "1"))
	registerRuntimeAgentRoutes(api, svc, NewAuthzService(store, pol))
	return &runtimeAgentsEnv{t: t, mux: mux}
}

func (e *runtimeAgentsEnv) post(id flowauth.Identity, status int, path, body string) (map[string]any, http.Header) {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(flowauth.ContextWithIdentity(req.Context(), id))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	if rec.Code != status {
		e.t.Fatalf("POST %s: status %d, want %d: %s", path, rec.Code, status, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out, rec.Header()
}

var hiveIdentity = flowauth.Identity{Subject: "hive", Username: "hive", Groups: []string{"service-hive"}, AuthMethod: "apikey"}

func TestRuntimeAgentRoutes(t *testing.T) {
	l := &agentRuntimeLauncher{Driver: stub.New(), running: map[string]bool{"up": true, "down": false}}
	e := newRuntimeAgentsEnv(t, l, true)
	check := func(out map[string]any, status, agent, container string) {
		t.Helper()
		if out["status"] != status || out["agent_id"] != agent || (container != "" && out["container_id"] != container) {
			t.Errorf("answer = %v, want %s %s %s", out, status, agent, container)
		}
	}

	out, _ := e.post(hiveIdentity, 200, "/v1/runtime/agents/up/start", `{"agent_id":"up","wake_spec":null}`)
	check(out, "already_running", "up", "cid-up")
	out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/down/start", `{"agent_id":"down"}`)
	check(out, "started", "down", "cid-down")
	out, _ = e.post(hiveIdentity, 422, "/v1/runtime/agents/new/start", `{"agent_id":"new","wake_spec":null}`)
	check(out, "not_wakeable", "new", "")
	if out["error"] != "no wake spec" {
		t.Errorf("error = %v", out["error"])
	}

	// Created from the spec; Nexus-only and unknown fields are ignored.
	out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/new/start", `{"agent_id":"new","wake_spec":{
		"node_url":"http://n1","node_id":"n1","vm_name":"vm","network_id":"net","tags":["agent"],"root_size":"10G","stopped_ttl_sec":5,
		"cores":3,"memory_gib":6,"env":{"ROLE":"x"},"restart_policy":"always","runs_as":"new","shares":["s1"],
		"state_drive":"st","secrets_drive":"se","secrets_drive_read_only":true,"max_idle_minutes":1,"max_duration_minutes":2,
		"something_new":[1,2]}}`)
	check(out, "started", "new", "cid-new")
	if len(l.created) != 1 {
		t.Fatalf("created %d", len(l.created))
	}
	cs := l.created[0]
	if cs.Cores != 3 || cs.MemoryGiB != 6 || cs.Env["ROLE"] != "x" || cs.RestartPolicy != "always" ||
		cs.StateVolume != "st" || cs.SecretsVolume != "se" || !cs.SecretsReadOnly || len(cs.Shares) != 1 || cs.NetworkID != "" ||
		cs.IdleTimeoutSec != 60 || cs.MaxDurationSec != 120 || cs.RootSize != "" {
		t.Errorf("spec = %+v", cs)
	}

	// The wire form leaves default values out and may write numbers as strings.
	e.post(hiveIdentity, 200, "/v1/runtime/agents/wire/start", `{"agent_id":"wire","wake_spec":{"state_drive":"st","cores":"3","drives":[{"id":"d"}]}}`)
	if cs := l.created[len(l.created)-1]; cs.AgentID != "wire" || cs.Cores != 3 || cs.SecretsReadOnly {
		t.Errorf("wire form spec = %+v", cs)
	}

	// Capacity answers carry the retry time twice.
	l.result = &domain.WakeAgentResult{Status: domain.WakeStatusCapacityExceeded, RetryAfter: 1500 * time.Millisecond}
	out, h := e.post(hiveIdentity, 429, "/v1/runtime/agents/full/start", `{"agent_id":"full","wake_spec":{}}`)
	check(out, "capacity_exceeded", "full", "")
	if out["retry_after_seconds"] != float64(2) || h.Get("Retry-After") != "2" {
		t.Errorf("retry: %v %q", out, h.Get("Retry-After"))
	}
	l.result = nil

	// Bad requests.
	e.post(hiveIdentity, 400, "/v1/runtime/agents/a/start", `{"agent_id":"b"}`)
	e.post(hiveIdentity, 400, "/v1/runtime/agents/a/start", `{"agent_id":`)
	e.post(hiveIdentity, 400, "/v1/runtime/agents/a/stop", `{"agent_id":"b"}`)
	e.post(hiveIdentity, 413, "/v1/runtime/agents/a/start", `{"agent_id":"a","x":"`+strings.Repeat("a", maxRuntimeAgentBody)+`"}`)

	// Stop is idempotent.
	for _, wasRunning := range []bool{true, false} {
		out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/up/stop", `{"agent_id":"up"}`)
		check(out, "stopped", "up", "")
		if got, ok := out["was_running"]; !ok || got != wasRunning {
			t.Errorf("was_running = %v (%v), want %v", got, ok, wasRunning)
		}
	}
	if out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/nobody/stop", `{}`); out["was_running"] != false {
		t.Errorf("without container: %v", out)
	}
	if out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/up/start", `{}`); out["status"] != "started" {
		t.Errorf("start: %v", out)
	} else if _, ok := out["was_running"]; ok {
		t.Errorf("start has was_running: %v", out)
	}
	out, _ = e.post(hiveIdentity, 200, "/v1/runtime/agents/up/stop", `{}`)
	check(out, "stopped", "up", "")
	if len(l.stopped) != 4 {
		t.Errorf("stopped = %v", l.stopped)
	}

	// Only the capability's holders.
	manager := flowauth.Identity{Subject: "manager", Username: "manager", AuthMethod: "oidc"}
	e.post(manager, 403, "/v1/runtime/agents/up/start", `{}`)
	e.post(manager, 403, "/v1/runtime/agents/up/stop", `{}`)
}

func TestRuntimeAgentRoutesClusterMode(t *testing.T) {
	l := &agentRuntimeLauncher{Driver: stub.New(), running: map[string]bool{"up": true}}
	// Not local mode: the API does not exist, whoever asks.
	e := newRuntimeAgentsEnv(t, l, false)
	e.post(hiveIdentity, 404, "/v1/runtime/agents/up/start", `{"agent_id":"up"}`)
	e.post(hiveIdentity, 404, "/v1/runtime/agents/up/stop", `{"agent_id":"up"}`)
	e.post(flowauth.Identity{Subject: "x", Username: "x"}, 404, "/v1/runtime/agents/up/stop", `{}`)
	// A runtime without persistent agents neither.
	e = newRuntimeAgentsEnv(t, stub.New(), true)
	e.post(hiveIdentity, 404, "/v1/runtime/agents/up/start", `{"agent_id":"up"}`)
}
