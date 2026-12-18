// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// newProviderFixture is a queue fixture in local mode without any work yet.
func newProviderFixture(t *testing.T, runtimeCfg string) *queueFixture {
	t.Helper()
	lf := newLivenessFixture(t, runtimeCfg, `{"combine_repo":"flow"}`)
	f := &queueFixture{livenessFixture: lf, ll: &limitedLauncher{inspectingLauncher: lf.l, limit: 10, fail: map[string]error{}}}
	f.restartFlow(false)
	f.svc.workers.defaults = WorkerDefaults{Image: "acp", Env: map[string]string{"FLOW_URL": "http://flow"},
		AgentProviders: &AgentProviderConfig{APIImage: "openai"}}
	return f
}

func (f *queueFixture) addProvider(t *testing.T, kind domain.AgentProviderKind, name string) *domain.AgentProvider {
	t.Helper()
	model, url, secret := "model-"+name, "http://localhost:1/"+name, domain.Secret("key-"+name)
	patch := &domain.AgentProviderPatch{Name: &name, Model: &model, Secret: &secret}
	if kind == domain.AgentProviderOpenAICompatible {
		patch.BaseURL = &url
	}
	p, err := f.svc.AddAgentProvider(context.Background(), kind, patch, "human")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *queueFixture) startWith(t *testing.T, id string, p domain.Priority, fields string) {
	t.Helper()
	if err := f.store.CreateWorkItem(context.Background(), &domain.WorkItem{ID: id, InstanceID: "ins_wk", Title: "T " + id,
		CurrentStepID: "stp_df_triage", Priority: p, Fields: withBranch(t, fields)}); err != nil {
		t.Fatal(err)
	}
	f.move(t, id, "trn_df_start")
}

func (f *queueFixture) spec(t *testing.T, id string) domain.WorkerSpec {
	t.Helper()
	for _, s := range slices.Backward(f.l.spawns) {
		if s.WorkItemID == id {
			return s
		}
	}
	t.Fatalf("no worker started for %s", id)
	return domain.WorkerSpec{}
}

func TestAgentProviders_WorkerPerKind(t *testing.T) {
	f := newProviderFixture(t, `{"env":{"ADJUTANT_LOCAL_MODE":"podman"}}`)
	f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.addProvider(t, domain.AgentProviderOpenAICompatible, "mac")
	f.addProvider(t, domain.AgentProviderOpenAICompatible, "mac2")
	f.startWith(t, "wi_a", "", `{}`)
	f.startWith(t, "wi_b", "", `{"agent_provider":"mac"}`)
	f.startWith(t, "wi_c", "", `{"agent_provider":"mac2","agent_model":"other"}`)

	check := func(id, key string, want map[string]string) {
		t.Helper()
		s := f.spec(t, id)
		if s.Image != "openai" || !s.HostGateway || len(s.Secrets) != 1 || s.Secrets[0].Path != "/run/workfort/provider/api-key" || s.Secrets[0].Data.Reveal() != key {
			t.Errorf("%s: image %s, %d secrets; want only its own provider's", id, s.Image, len(s.Secrets))
		}
		want["FLOW_URL"], want["FLOW_WORK_ITEM_ID"], want["ADJUTANT_LOCAL_MODE"] = "http://flow", id, "podman"
		for k, v := range want {
			if s.Env[k] != v {
				t.Errorf("%s: %s = %q, want %q", id, k, s.Env[k], v)
			}
		}
		for k, v := range s.Env {
			if strings.Contains(v, "key-") || k == "ADJUTANT_ACP_MODE" {
				t.Errorf("%s: unexpected %s", id, k)
			}
		}
	}
	check("wi_a", "key-work", map[string]string{"ADJUTANT_PROVIDER": "anthropic", "ADJUTANT_NATIVE_MODEL": "model-work",
		"ADJUTANT_NATIVE_API_KEY_FILE": "/run/workfort/provider/api-key"})
	check("wi_b", "key-mac", map[string]string{"ADJUTANT_PROVIDER": "openai-compatible", "ADJUTANT_NATIVE_MODEL": "model-mac",
		"ADJUTANT_NATIVE_BASE_URL": "http://localhost:1/mac", "ADJUTANT_NATIVE_API_KEY_FILE": "/run/workfort/provider/api-key"})
	check("wi_c", "key-mac2", map[string]string{"ADJUTANT_NATIVE_MODEL": "other", "ADJUTANT_NATIVE_BASE_URL": "http://localhost:1/mac2"})
	if got := len(f.l.status); got != 3 {
		t.Errorf("%d workers running, want 3", got)
	}
}

func TestProviderEnv_OptionalFiles(t *testing.T) {
	env, files := providerEnv(&domain.AgentProvider{Kind: domain.AgentProviderOpenAICompatible, Model: "m", BaseURL: "http://h"})
	if _, ok := env["ADJUTANT_NATIVE_API_KEY_FILE"]; ok || len(files) != 0 {
		t.Errorf("keyless: %v, %d files", env, len(files))
	}
	for auth, want := range map[domain.AgentProviderAuth]string{domain.AgentProviderAuthAPIKey: "x-api-key", domain.AgentProviderAuthBearer: "bearer"} {
		env, files = providerEnv(&domain.AgentProvider{Kind: domain.AgentProviderAnthropic, Model: "m", BaseURL: "http://gw", Auth: auth})
		if _, ok := env["ADJUTANT_NATIVE_API_KEY_FILE"]; ok || len(files) != 0 || env["ADJUTANT_ANTHROPIC_AUTH_SCHEME"] != want {
			t.Errorf("%s: %v, %d files", auth, env, len(files))
		}
	}
	for kind, name := range map[domain.AgentProviderKind]string{
		domain.AgentProviderOpenAICompatible: "ADJUTANT_NATIVE_TLS_CA", domain.AgentProviderAnthropic: "ADJUTANT_NATIVE_TLS_CA",
	} {
		env, files = providerEnv(&domain.AgentProvider{Kind: kind, Model: "m", Secret: "k", CACert: "pem"})
		if env[name] != "/run/workfort/provider/ca.pem" || len(files) != 2 || files[1].Data.Reveal() != "pem" {
			t.Errorf("%s: %v, %d files", kind, env, len(files))
		}
	}
}

func TestAgentProviders_Choice(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.addProvider(t, domain.AgentProviderAnthropic, "default")
	inst := f.addProvider(t, domain.AgentProviderAnthropic, "inst")
	f.addProvider(t, domain.AgentProviderAnthropic, "item")
	for _, tc := range []struct {
		cfg         runtimeInstanceConfig
		fields      string
		name, model string // empty name: nothing can be used
	}{
		{runtimeInstanceConfig{}, `{}`, "default", "model-default"},
		{runtimeInstanceConfig{AgentModel: "x"}, `{}`, "default", "x"},
		{runtimeInstanceConfig{AgentProvider: "inst", AgentModel: "x"}, `{}`, "inst", "x"},
		{runtimeInstanceConfig{AgentProvider: inst.ID}, `{}`, "inst", "model-inst"},
		{runtimeInstanceConfig{AgentProvider: "inst", AgentModel: "x"}, `{"agent_model":"y"}`, "inst", "y"},
		{runtimeInstanceConfig{AgentProvider: "inst", AgentModel: "x"}, `{"agent_provider":"item"}`, "item", "model-item"},
		{runtimeInstanceConfig{AgentProvider: "inst"}, `{"agent_provider":"item","agent_model":"y"}`, "item", "y"},
		{runtimeInstanceConfig{AgentProvider: "inst"}, `{"agent_provider":"gone"}`, "", ""},
		{runtimeInstanceConfig{AgentProvider: "gone"}, `{}`, "", ""},
		{runtimeInstanceConfig{}, `{"agent_provider":5}`, "", ""},
	} {
		p, err := f.svc.chooseAgentProvider(context.Background(), tc.cfg, &domain.WorkItem{Fields: json.RawMessage(tc.fields)})
		if tc.name == "" {
			if err == nil {
				t.Errorf("%+v %s: fell back to %s", tc.cfg, tc.fields, p.Name)
			}
			continue
		}
		if err != nil || p.Name != tc.name || p.Model != tc.model {
			t.Errorf("%+v %s: %+v, %v", tc.cfg, tc.fields, p, err)
		}
	}
}

func TestAgentProviders_WaitAndWake(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.ll.limit = 2
	f.startWith(t, "wi_low", domain.PriorityLow, `{}`)
	f.startWith(t, "wi_named", domain.PriorityCritical, `{"agent_provider":"later"}`)
	f.startWith(t, "wi_high", domain.PriorityHigh, `{}`)

	for range 3 {
		f.svc.retryQueuedSpawns(spawnWake{all: true})
	}
	info := f.info(t, "wi_low")
	if info.State != WorkerStateWaitingProvider || info.SpawnQueue == nil || info.SpawnQueue.LastError != "no agent provider is set up" {
		t.Fatalf("info = %+v, queue %+v", info, info.SpawnQueue)
	}
	if msgs := f.chat.all(); len(msgs) != 3 || !strings.Contains(strings.Join(msgs, "\n"), `agent provider "later" does not exist`) {
		t.Fatalf("notices = %v, want one per item", msgs)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnQueued] != 3 || n[domain.AuditEventWorkerSpawnFailed] != 0 {
		t.Fatalf("audits = %v", n)
	}
	wantIDs(t, "attempts", f.ll.attempts)

	// The default arrives: the item that names another provider stays behind
	// and does not hold the others back, although it is the most urgent.
	f.addProvider(t, domain.AgentProviderAnthropic, "first")
	wantIDs(t, "started", f.ll.started, "wi_high", "wi_low")
	if s := f.info(t, "wi_named").State; s != WorkerStateWaitingProvider {
		t.Fatalf("state = %s", s)
	}
	f.move(t, "wi_low", "trn_df_review")
	f.startWith(t, "wi_new", "", `{}`)
	wantIDs(t, "started", f.ll.started, "wi_high", "wi_low", "wi_new")

	// Its own provider arrives while all slots are taken.
	f.addProvider(t, domain.AgentProviderAnthropic, "later")
	if s := f.info(t, "wi_named").State; s != WorkerStateWaiting {
		t.Fatalf("state = %s", s)
	}
	f.move(t, "wi_new", "trn_df_review")
	wantIDs(t, "started", f.ll.started, "wi_high", "wi_low", "wi_new", "wi_named")
	if s := f.spec(t, "wi_named").AgentProvider; s != "later" {
		t.Errorf("provider = %s", s)
	}
	if msgs := f.chat.all(); len(slices.DeleteFunc(msgs, func(m string) bool { return !strings.Contains(m, "wi_named") })) != 1 {
		t.Errorf("notices = %v, want one for wi_named", msgs)
	}
}

func TestAgentProviders_DoesNotOvertakeSlotQueue(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.addProvider(t, domain.AgentProviderAnthropic, "first")
	f.ll.limit = 1
	f.startWith(t, "wi_a", "", `{}`)
	f.startWith(t, "wi_b", "", `{}`)
	f.startWith(t, "wi_c", "", `{"agent_provider":"later"}`)
	f.ll.limit = 2 // not noticed until wi_b is due
	f.addProvider(t, domain.AgentProviderAnthropic, "later")
	wantIDs(t, "started", f.ll.started, "wi_a")
	f.svc.retryQueuedSpawns(spawnWake{all: true})
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_b")
}

func TestAgentProviders_LeavingTheStepEndsTheWait(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.startWith(t, "wi_a", "", `{}`)
	f.move(t, "wi_a", "trn_df_review")
	f.addProvider(t, domain.AgentProviderAnthropic, "p")
	wantIDs(t, "started", f.ll.started)
}

func TestAgentProviders_ChangeAppliesToNextWorker(t *testing.T) {
	f := newProviderFixture(t, `{"image":"mine"}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "p")
	f.startWith(t, "wi_a", "", `{}`)
	secret := domain.Secret("key-new")
	if _, err := f.svc.UpdateAgentProvider(context.Background(), p.ID, &domain.AgentProviderPatch{Secret: &secret}, "human"); err != nil {
		t.Fatal(err)
	}
	if len(f.l.spawns) != 1 || len(f.l.teardowns) != 0 {
		t.Fatalf("%d spawns, teardowns %v; want the running worker left alone", len(f.l.spawns), f.l.teardowns)
	}
	if _, err := f.svc.RestartItemWorker(context.Background(), "wi_a", "human"); err != nil {
		t.Fatal(err)
	}
	if s := f.spec(t, "wi_a"); s.Secrets[0].Data.Reveal() != "key-new" || s.Image != "mine" {
		t.Errorf("image %s; the next worker must have the new key and the instance's image", s.Image)
	}
}

func TestAgentProviders_StripDaemonACPModePin(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.svc.workers.defaults.Env["ADJUTANT_ACP_MODE"] = "claude-agent-acp"
	f.addProvider(t, domain.AgentProviderAnthropic, "p")
	f.startWith(t, "wi_a", "", `{}`)
	s := f.spec(t, "wi_a")
	if v, ok := s.Env["ADJUTANT_ACP_MODE"]; ok {
		t.Errorf("ADJUTANT_ACP_MODE = %q survived the local provider", v)
	}
	if s.Image != "openai" || s.Env["ADJUTANT_PROVIDER"] != "anthropic" {
		t.Errorf("image %s, provider %q; want the local provider worker", s.Image, s.Env["ADJUTANT_PROVIDER"])
	}
}

func TestAgentProviders_NoImage(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.svc.workers.defaults.AgentProviders.APIImage = ""
	f.addProvider(t, domain.AgentProviderAnthropic, "p")
	f.startWith(t, "wi_a", "", `{}`)
	if info := f.info(t, "wi_a"); info.State != "spawn_failed" || !strings.Contains(info.LastSpawnError, "--local-native-worker-image") {
		t.Errorf("info = %+v", info)
	}
	wantIDs(t, "attempts", f.ll.attempts)
}

func TestAgentProviders_CredentialsFileWins(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "p")
	f.svc.workers.defaults.AgentProviders.CredentialsFile = true
	ctx := context.Background()
	_, addErr := f.svc.AddAgentProvider(ctx, domain.AgentProviderAnthropic, &domain.AgentProviderPatch{}, "a")
	_, updateErr := f.svc.UpdateAgentProvider(ctx, p.ID, &domain.AgentProviderPatch{}, "a")
	for _, err := range []error{addErr, updateErr} {
		if !errors.Is(err, domain.ErrInvalidState) || !strings.Contains(err.Error(), "--local-model-credentials-file") {
			t.Errorf("err = %v", err)
		}
	}
	f.startWith(t, "wi_a", "", `{}`)
	s := f.spec(t, "wi_a")
	if s.Image != "acp" || len(s.Secrets) != 0 || s.HostGateway {
		t.Errorf("image %s, %d secrets, host gateway %v; want a worker as before", s.Image, len(s.Secrets), s.HostGateway)
	}
	for _, k := range []string{"ADJUTANT_PROVIDER", "ADJUTANT_ACP_MODE"} {
		if v, ok := s.Env[k]; ok {
			t.Errorf("%s = %q, want unset", k, v)
		}
	}
	if err := f.svc.RemoveAgentProvider(ctx, p.ID, "a"); err != nil {
		t.Errorf("remove: %v", err)
	}
}

func TestAgentProviders_References(t *testing.T) {
	f := newProviderFixture(t, `{"agent_provider":"inst","worker_identity":"flow-worker"}`)
	ctx := context.Background()
	def := f.addProvider(t, domain.AgentProviderAnthropic, "def")
	inst := f.addProvider(t, domain.AgentProviderAnthropic, "inst")
	item := f.addProvider(t, domain.AgentProviderAnthropic, "item")
	f.startWith(t, "wi_a", "", `{"agent_provider":"`+item.ID+`"}`)

	for _, p := range []*domain.AgentProvider{def, inst, item} {
		if err := f.svc.RemoveAgentProvider(ctx, p.ID, "a"); !errors.Is(err, domain.ErrHasDependencies) {
			t.Errorf("remove %s: %v", p.Name, err)
		}
	}
	renamed := "renamed"
	if _, err := f.svc.UpdateAgentProvider(ctx, inst.ID, &domain.AgentProviderPatch{Name: &renamed}, "a"); !errors.Is(err, domain.ErrHasDependencies) {
		t.Errorf("rename a provider used by name: %v", err)
	}
	if _, err := f.svc.UpdateAgentProvider(ctx, item.ID, &domain.AgentProviderPatch{Name: &renamed}, "a"); err != nil {
		t.Errorf("rename a provider used by ID: %v", err)
	}
	f.move(t, "wi_a", "trn_df_review")
	if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_a", TransitionID: "trn_df_review_close", ActorAgentID: "lead", CallerIDs: []string{"lead"}, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveAgentProvider(ctx, item.ID, "a"); err != nil {
		t.Errorf("remove after its work item closed: %v", err)
	}
}
