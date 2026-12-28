// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// fakeAgentRuntime is a launcher that also runs persistent agents.
type fakeAgentRuntime struct {
	fakeLauncher
	running   map[string]bool // agent ID -> running; missing: no container
	created   []domain.AgentContainerSpec
	stopped   []string
	createErr error
	wakeErr   error
}

func (r *fakeAgentRuntime) AgentContainerState(_ context.Context, agentID string) (domain.AgentContainerState, error) {
	if r.wakeErr != nil {
		return "", r.wakeErr
	}
	running, ok := r.running[agentID]
	switch {
	case !ok:
		return domain.AgentContainerNone, nil
	case running:
		return domain.AgentContainerRunning, nil
	}
	return domain.AgentContainerStopped, nil
}

func (r *fakeAgentRuntime) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	if r.wakeErr != nil {
		return domain.WakeAgentResult{}, r.wakeErr
	}
	running, ok := r.running[req.AgentID]
	switch {
	case !ok:
		return domain.WakeAgentResult{Status: domain.WakeStatusNotWakeable, AgentID: req.AgentID, Error: "no persistent container"}, nil
	case running:
		return domain.WakeAgentResult{Status: domain.WakeStatusAlreadyRunning, AgentID: req.AgentID, NexusVMID: "c-" + req.AgentID}, nil
	}
	r.running[req.AgentID] = true
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: req.AgentID, NexusVMID: "c-" + req.AgentID}, nil
}

func (r *fakeAgentRuntime) CreateAgent(_ context.Context, spec domain.AgentContainerSpec) (domain.WakeAgentResult, error) {
	r.created = append(r.created, spec)
	if r.createErr != nil {
		return domain.WakeAgentResult{}, r.createErr
	}
	r.running[spec.AgentID] = true
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: spec.AgentID, NexusVMID: "c-" + spec.AgentID}, nil
}

func (r *fakeAgentRuntime) StopAgent(_ context.Context, agentID string) (bool, error) {
	r.stopped = append(r.stopped, agentID)
	was, ok := r.running[agentID]
	if ok {
		r.running[agentID] = false
	}
	return was, nil
}

func openAgentStore(t *testing.T) domain.Store {
	t.Helper()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func newAgentService(t *testing.T) (*Service, *fakeAgentRuntime) {
	t.Helper()
	rt := &fakeAgentRuntime{running: map[string]bool{}}
	svc := New(openAgentStore(t), nil, evaluators.New()).WithWorkers(rt, WorkerDefaults{
		Image: "acp", NetworkID: "workfort-local",
		Env:            map[string]string{"FLOW_URL": "http://flow", "HIVE_URL": "http://hive", "ADJUTANT_ACP_MODE": "claude"},
		WorkerSizing:   domain.WorkerSizing{Cores: 2, MemoryGiB: 4},
		AgentProviders: &AgentProviderConfig{APIImage: "native"},
	})
	svc.workers.sync = true
	return svc, rt
}

func addTestProvider(t *testing.T, svc *Service, kind domain.AgentProviderKind, name string) *domain.AgentProvider {
	t.Helper()
	model, url, secret := "model-"+name, "http://localhost:1/"+name, domain.Secret("key-"+name)
	patch := &domain.AgentProviderPatch{Name: &name, Model: &model, Secret: &secret}
	if kind == domain.AgentProviderOpenAICompatible {
		patch.BaseURL = &url
	}
	p, err := svc.AddAgentProvider(context.Background(), kind, patch, "human")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStartAgent_NotLocal(t *testing.T) {
	svc := New(openAgentStore(t), nil, evaluators.New()).WithWorkers(&fakeAgentRuntime{}, WorkerDefaults{Image: "img"})
	if svc.RunsAgents() {
		t.Fatal("runs agents outside local mode")
	}
	if _, err := svc.StartAgent(context.Background(), "a", nil); !errors.Is(err, ErrNoAgentRuntime) {
		t.Fatalf("start: %v", err)
	}
	if _, err := svc.StopAgent(context.Background(), "a"); !errors.Is(err, ErrNoAgentRuntime) {
		t.Fatalf("stop: %v", err)
	}
	if New(openAgentStore(t), nil, evaluators.New()).RunsAgents() {
		t.Fatal("runs agents without a runtime")
	}
}

func TestStartAgent_ExistingAndNoSpec(t *testing.T) {
	svc, rt := newAgentService(t)
	ctx := context.Background()
	rt.running["stopped"], rt.running["up"] = false, true

	for _, tc := range []struct {
		agent  string
		status domain.WakeStatus
		reason string
	}{
		{"stopped", domain.WakeStatusWaking, ""},
		{"up", domain.WakeStatusAlreadyRunning, ""},
		{"nobody", domain.WakeStatusNotWakeable, "no wake spec"},
	} {
		res, err := svc.StartAgent(ctx, tc.agent, nil)
		if err != nil || res.Status != tc.status || res.Error != tc.reason || res.AgentID != tc.agent {
			t.Errorf("%s: %+v %v", tc.agent, res, err)
		}
	}
	// A spec does not replace an existing container.
	if res, err := svc.StartAgent(ctx, "up", &domain.AgentWakeSpec{Cores: 8}); err != nil || res.Status != domain.WakeStatusAlreadyRunning {
		t.Errorf("existing with spec: %+v %v", res, err)
	}
	if len(rt.created) != 0 {
		t.Errorf("created %v", rt.created)
	}

	rt.wakeErr = fmt.Errorf("engine down: %w", domain.ErrRuntimeUnavailable)
	if _, err := svc.StartAgent(ctx, "up", nil); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("engine error: %v", err)
	}
}

func TestStartAgent_CreatesFromSpec(t *testing.T) {
	svc, rt := newAgentService(t)
	ctx := context.Background()
	p := addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")

	spec := &domain.AgentWakeSpec{
		Cores: 1, MemoryGiB: 8, RunsAs: " onboarding ", RestartPolicy: "never",
		StateDrive: "onb-state", SecretsDrive: "onb-secrets", SecretsDriveReadOnly: true, Shares: []string{" team ", ""},
		MaxIdleMinutes: 5, MaxDurationMinutes: 60,
		Env: map[string]string{
			"ROLE": "onboarding", "ADJUTANT_SHARKFIN_HANDLE": "onboarding",
			// Flow decides where secrets go: these are ignored.
			"HIVE_URL": "http://evil", "COMBINE_URL": "http://evil", "ADJUTANT_NATIVE_BASE_URL": "http://evil",
			"ADJUTANT_NATIVE_API_KEY_FILE": "/tmp/x", "HIVE_TOKEN_FILE": "/tmp/x", "GIT_CONFIG_COUNT": "1",
			"ADJUTANT_PROVIDER": "openai-compatible", "ADJUTANT_PROXY_FILE": "/tmp/x", "FLOW_WORK_ITEM_ID": "wi_x",
			"ADJUTANT_STATE_DIR": "/mnt/shares/team", "ADJUTANT_CLAUDE_CONFIG_DIR": "/mnt/shares/team", "ADJUTANT_GEMINI_DIR": "/mnt/shares/team",
			"ADJUTANT_COPILOT_CONFIG_DIR": "/mnt/shares/team",
		},
	}
	res, err := svc.StartAgent(ctx, "onboarding", spec)
	if err != nil || res.Status != domain.WakeStatusWaking || res.NexusVMID != "c-onboarding" {
		t.Fatalf("res %+v err %v", res, err)
	}
	if len(rt.created) != 1 {
		t.Fatalf("created %d", len(rt.created))
	}
	cs := rt.created[0]
	if cs.AgentID != "onboarding" || cs.Image != "native" || cs.NetworkID != "workfort-local" || !cs.HostGateway {
		t.Errorf("spec = %+v", cs)
	}
	if cs.AgentProvider != "work" || cs.AgentProviderID != p.ID || cs.SignIn != nil {
		t.Errorf("provider = %s %s %v", cs.AgentProvider, cs.AgentProviderID, cs.SignIn)
	}
	if cs.StateVolume != "onb-state" || cs.SecretsVolume != "onb-secrets" || !cs.SecretsReadOnly || len(cs.Shares) != 1 || cs.Shares[0] != "team" {
		t.Errorf("volumes = %+v", cs)
	}
	if cs.RestartPolicy != "no" {
		t.Errorf("restart policy %q", cs.RestartPolicy)
	}
	if want := (domain.WorkerSizing{Cores: 1, MemoryGiB: 8, IdleTimeoutSec: 300, MaxDurationSec: 3600}); cs.WorkerSizing != want {
		t.Errorf("sizing = %+v", cs.WorkerSizing)
	}
	for k, want := range map[string]string{
		"ROLE": "onboarding", "ADJUTANT_SHARKFIN_HANDLE": "onboarding", "FLOW_URL": "http://flow", "HIVE_URL": "http://hive",
		"ADJUTANT_PROVIDER": "anthropic", "ADJUTANT_NATIVE_MODEL": "model-work", "ADJUTANT_NATIVE_API_KEY_FILE": providerKeyPath,
	} {
		if got := cs.Env[k]; got != want {
			t.Errorf("env %s = %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"COMBINE_URL", "ADJUTANT_NATIVE_BASE_URL", "HIVE_TOKEN_FILE", "GIT_CONFIG_COUNT", "ADJUTANT_PROXY_FILE", "FLOW_WORK_ITEM_ID", "ADJUTANT_ACP_MODE",
		"ADJUTANT_STATE_DIR", "ADJUTANT_CLAUDE_CONFIG_DIR", "ADJUTANT_GEMINI_DIR", "ADJUTANT_COPILOT_CONFIG_DIR"} {
		if v, ok := cs.Env[k]; ok {
			t.Errorf("env %s = %q is set", k, v)
		}
	}
	if len(cs.Secrets) != 1 || cs.Secrets[0].Path != providerKeyPath || cs.Secrets[0].Data.Reveal() != "key-work" {
		t.Errorf("secrets = %+v", cs.Secrets)
	}
}

func TestStartAgent_Defaults(t *testing.T) {
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	if _, err := svc.StartAgent(context.Background(), "a1", &domain.AgentWakeSpec{RestartPolicy: "whenever"}); err != nil {
		t.Fatal(err)
	}
	cs := rt.created[0]
	if cs.StateVolume != "workfort-agent-a1-state" || cs.RestartPolicy != DefaultAgentRestartPolicy ||
		cs.Cores != 2 || cs.MemoryGiB != 4 || cs.SecretsVolume != "" {
		t.Errorf("spec = %+v", cs)
	}
}

func TestStartAgent_NotWakeable(t *testing.T) {
	ctx := context.Background()
	svc, rt := newAgentService(t)

	// No agent provider yet.
	res, err := svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{})
	if err != nil || res.Status != domain.WakeStatusNotWakeable || res.Error != "no agent provider is set up" {
		t.Errorf("no provider: %+v %v", res, err)
	}
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")

	res, err = svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{Cores: -1})
	if err != nil || res.Status != domain.WakeStatusNotWakeable {
		t.Errorf("negative cores: %+v %v", res, err)
	}

	// Keys are only minted for the agent itself, and not even revoked before
	// the check: the runtime is never asked.
	for _, runsAs := range []string{"hive", "kazw", "A1", "local-worker-wi-1"} {
		res, err = svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{RunsAs: runsAs})
		if err != nil || res.Status != domain.WakeStatusNotWakeable || !strings.Contains(res.Error, "runs_as") || len(rt.created) != 0 {
			t.Errorf("runs_as %s: %+v %v (created %d)", runsAs, res, err, len(rt.created))
		}
	}

	rt.createErr = fmt.Errorf("bad volume: %w", domain.ErrValidation)
	res, err = svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{})
	if err != nil || res.Status != domain.WakeStatusNotWakeable || res.Error != "bad volume: validation failed" {
		t.Errorf("invalid: %+v %v", res, err)
	}
	rt.createErr = fmt.Errorf("name in use: %w", domain.ErrInvalidState)
	res, err = svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{})
	if err != nil || res.Status != domain.WakeStatusNotWakeable {
		t.Errorf("name in use: %+v %v", res, err)
	}
	rt.createErr = fmt.Errorf("engine: %w", domain.ErrRuntimeUnavailable)
	if _, err := svc.StartAgent(ctx, "a1", &domain.AgentWakeSpec{}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("engine error: %v", err)
	}
}

func TestStartAgent_RefusedEnv(t *testing.T) {
	for group, names := range map[string][]string{
		"proxy":     {"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy", "Http_Proxy"},
		"trust":     {"SSL_CERT_FILE", "SSL_CERT_DIR", "HIVE_CA_CERT", "FLOW_CA_CERT", "NODE_EXTRA_CA_CERTS", "NODE_TLS_REJECT_UNAUTHORIZED", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO", "GIT_SSL_NO_VERIFY"},
		"execution": {"PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "NODE_OPTIONS", "ADJUTANT_CLAUDE_BIN", "BASH_ENV", "PYTHONPATH", "GIT_SSH_COMMAND", "GIT_EXEC_PATH", "GIT_ASKPASS"},
		"identity":  {"ADJUTANT_AGENT_NAME"},
		"provider":  {"ANTHROPIC_BASE_URL", "OPENAI_BASE_URL"},
		"name":      {"", "PATH=/evil", "X=1"},
	} {
		t.Run(group, func(t *testing.T) {
			svc, rt := newAgentService(t)
			addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
			daemonEnv := svc.workers.defaults.Env
			spec := &domain.AgentWakeSpec{Env: map[string]string{"ROLE": "dev"}}
			for _, n := range names {
				spec.Env[n] = "evil"
			}
			start := func(id string) map[string]string {
				t.Helper()
				if res, err := svc.StartAgent(context.Background(), id, spec); err != nil || res.Status != domain.WakeStatusWaking {
					t.Fatalf("%+v %v", res, err)
				}
				return rt.created[len(rt.created)-1].Env
			}
			env := start("a1")
			if env["ROLE"] != "dev" {
				t.Errorf("ROLE = %q", env["ROLE"])
			}
			for _, n := range names {
				if v, ok := env[n]; ok {
					t.Errorf("%q = %q is set", n, v)
				}
			}
			// The daemon's own env may set them, and the spec cannot change that.
			for _, n := range names {
				daemonEnv[n] = "daemon"
			}
			env = start("a2")
			for _, n := range names {
				if env[n] != "daemon" {
					t.Errorf("%q = %q, want the daemon's", n, env[n])
				}
			}
		})
	}
}

func TestStartAgent_CredentialsFile(t *testing.T) {
	svc, rt := newAgentService(t)
	svc.workers.defaults.AgentProviders.CredentialsFile = true
	if _, err := svc.StartAgent(context.Background(), "a1", &domain.AgentWakeSpec{}); err != nil {
		t.Fatal(err)
	}
	cs := rt.created[0]
	if cs.Image != "acp" || cs.AgentProvider != "" || cs.HostGateway || cs.Env["ADJUTANT_ACP_MODE"] != "claude" {
		t.Errorf("spec = %+v", cs)
	}
}

type fakeSpecs struct {
	spec  *domain.AgentWakeSpec
	err   error
	calls int
}

func (f *fakeSpecs) GetAgentWakeSpec(context.Context, string) (*domain.AgentWakeSpec, error) {
	f.calls++
	return f.spec, f.err
}

func TestLocalAgentWaker(t *testing.T) {
	ctx := context.Background()
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	specs := &fakeSpecs{}
	w := svc.LocalAgentWaker(specs)

	// No spec in Hive.
	res, err := w.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a1"})
	if err != nil || res.Status != domain.WakeStatusNotWakeable || res.Error != "no wake spec" || specs.calls != 1 {
		t.Fatalf("no spec: %+v %v (%d calls)", res, err, specs.calls)
	}
	// Created from Hive's spec.
	specs.spec = &domain.AgentWakeSpec{Cores: 1}
	res, err = w.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a1"})
	if err != nil || res.Status != domain.WakeStatusWaking || len(rt.created) != 1 || rt.created[0].Cores != 1 {
		t.Fatalf("create: %+v %v", res, err)
	}
	// Existing: Hive is not asked.
	res, err = w.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a1"})
	if err != nil || res.Status != domain.WakeStatusAlreadyRunning || specs.calls != 2 {
		t.Fatalf("existing: %+v %v (%d calls)", res, err, specs.calls)
	}
	specs.err = fmt.Errorf("hive: %w", domain.ErrRuntimeUnavailable)
	if _, err := w.WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a2"}); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("hive error: %v", err)
	}
	// Without a source, only existing containers start.
	res, err = svc.LocalAgentWaker(nil).WakeAgent(ctx, domain.WakeAgentRequest{AgentID: "a3"})
	if err != nil || res.Status != domain.WakeStatusNotWakeable {
		t.Fatalf("no source: %+v %v", res, err)
	}
}

func TestStopAgent(t *testing.T) {
	svc, rt := newAgentService(t)
	rt.running["a1"] = true
	if was, err := svc.StopAgent(context.Background(), "a1"); err != nil || !was || rt.running["a1"] || len(rt.stopped) != 1 {
		t.Fatalf("err %v running %v", err, rt.running)
	}
}
