// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// addSignIn adds a sign-in provider, which has no key.
func (f *queueFixture) addSignIn(t *testing.T, kind domain.AgentProviderKind, name string) *domain.AgentProvider {
	t.Helper()
	model := "model-" + name
	p, err := f.svc.AddAgentProvider(context.Background(), kind, &domain.AgentProviderPatch{Name: &name, Model: &model}, "human")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f *queueFixture) signedIn(t *testing.T, p *domain.AgentProvider) *domain.AgentProvider {
	t.Helper()
	got, err := f.svc.MarkAgentProviderSignedIn(context.Background(), p.ID, "human")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSignIn_WorkerSpec(t *testing.T) {
	f := newProviderFixture(t, `{"env":{"COPILOT_GITHUB_TOKEN":"zz-instance","ADJUTANT_ACP_MODE":"codex","KEEP":"1"}}`)
	f.svc.workers.defaults.Env["ADJUTANT_CLAUDE_CREDENTIALS_FILE"] = "/run/zz"
	f.svc.workers.defaults.Env["ADJUTANT_GEMINI_TOKEN_FILE"] = "/run/zz"
	claude := f.signedIn(t, f.addSignIn(t, domain.AgentProviderClaude, "claude"))
	claude2 := f.signedIn(t, f.addSignIn(t, domain.AgentProviderClaude, "claude2"))
	agy := f.signedIn(t, f.addSignIn(t, domain.AgentProviderAntigravity, "agy"))
	copilot := f.signedIn(t, f.addSignIn(t, domain.AgentProviderGitHubCopilot, "copilot"))
	f.startWith(t, "wi_claude", "", `{"agent_provider":"claude"}`)
	f.startWith(t, "wi_claude2", "", `{"agent_provider":"claude2","agent_model":"other"}`)
	f.startWith(t, "wi_agy", "", `{"agent_provider":"agy"}`)
	f.startWith(t, "wi_copilot", "", `{"agent_provider":"copilot"}`)

	check := func(id string, p *domain.AgentProvider, mount string, want map[string]string) {
		t.Helper()
		s := f.spec(t, id)
		if s.Image != "acp" || len(s.Secrets) != 0 || s.AgentProviderID != p.ID || s.AgentProviderGeneration != 1 || !s.HostGateway {
			t.Errorf("%s: spec = %+v", id, s)
		}
		si, _ := p.Kind.SignIn()
		if s.SignIn == nil || s.SignIn.Volume != "workfort-signin-"+p.ID || s.SignIn.Mount != mount || !slices.Equal(s.SignIn.IsolatedSubfolders, si.IsolatedSubfolders) {
			t.Errorf("%s: sign-in = %+v", id, s.SignIn)
		}
		want["ADJUTANT_LOCAL_MODE"], want["KEEP"], want["FLOW_WORK_ITEM_ID"] = "true", "1", id
		for k, v := range want {
			if s.Env[k] != v {
				t.Errorf("%s: %s = %q, want %q", id, k, s.Env[k], v)
			}
		}
		for _, k := range domain.SignInStrippedEnv {
			if _, ok := s.Env[k]; ok {
				t.Errorf("%s: %s is set", id, k)
			}
		}
		for k := range s.Env {
			if strings.HasPrefix(k, "ADJUTANT_NATIVE_") || k == "ADJUTANT_PROVIDER" {
				t.Errorf("%s: adjutant-native setting %s", id, k)
			}
		}
	}
	check("wi_claude", claude, "/state/claude", map[string]string{"ADJUTANT_ACP_MODE": "claude", "ANTHROPIC_MODEL": "model-claude"})
	check("wi_claude2", claude2, "/state/claude", map[string]string{"ADJUTANT_ACP_MODE": "claude", "ANTHROPIC_MODEL": "other"})
	check("wi_agy", agy, "/state/gemini", map[string]string{"ADJUTANT_ACP_MODE": "agy", "AGY_CLI_MODEL": "model-agy"})
	check("wi_copilot", copilot, "/state/copilot", map[string]string{"ADJUTANT_ACP_MODE": "copilot", "COPILOT_MODEL": "model-copilot",
		"ADJUTANT_COPILOT_CONFIG_DIR": "/state/copilot"})
	// Two accounts of the same kind never share a sign-in.
	if f.spec(t, "wi_claude").SignIn.Volume == f.spec(t, "wi_claude2").SignIn.Volume {
		t.Error("two claude accounts share a volume")
	}
}

func TestSignIn_NoImage(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	f.svc.workers.defaults.Image = ""
	f.signedIn(t, f.addSignIn(t, domain.AgentProviderClaude, "claude"))
	f.startWith(t, "wi_a", "", `{}`)
	if info := f.info(t, "wi_a"); info.State != "spawn_failed" || !strings.Contains(info.LastSpawnError, "--local-worker-image") {
		t.Errorf("info = %+v", info)
	}
}

func TestSignIn_WaitsForSignIn(t *testing.T) {
	f := newProviderFixture(t, `{}`)
	p := f.addSignIn(t, domain.AgentProviderClaude, "claude") // the default
	f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)
	f.startWith(t, "wi_a", "", `{}`)
	for range 3 {
		f.svc.retryQueuedSpawns(spawnWake{all: true})
	}
	info := f.info(t, "wi_a")
	if info.State != WorkerStateWaitingSignIn || info.SpawnQueue == nil || info.SpawnQueue.LastError != `agent provider "claude" needs a sign-in` ||
		info.AgentProvider == nil || info.AgentProvider.Status != domain.AgentProviderSignInRequired {
		t.Fatalf("info = %+v, queue %+v", info, info.SpawnQueue)
	}
	wantIDs(t, "started", f.ll.started)
	msgs := f.noticesFor("wi_a")
	if len(msgs) != 1 || !strings.Contains(msgs[0], "needs a sign-in") || !strings.Contains(msgs[0], "flow providers signed-in") {
		t.Fatalf("notices = %q, want one about the sign-in", msgs)
	}
	// Renaming does not help; it never moves to the other provider.
	model := "m2"
	f.update(t, p, domain.AgentProviderPatch{Model: &model})
	wantIDs(t, "started", f.ll.started)

	f.signedIn(t, p)
	f.wantStatus(t, p, domain.AgentProviderReady)
	wantIDs(t, "started", f.ll.started, "wi_a")
	if s := f.spec(t, "wi_a"); s.AgentProviderID != p.ID || s.AgentProviderGeneration != 1 {
		t.Errorf("spec = %+v", s)
	}
	if n := auditTypes(t, f.store, ""); n[domain.AuditEventAgentProviderSignedIn] != 1 {
		t.Errorf("audits = %v", n)
	}
	if _, err := f.svc.MarkAgentProviderSignedIn(context.Background(), "prv_x", "human"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown provider: %v", err)
	}
	work, _ := f.svc.findAgentProvider(context.Background(), "work")
	if _, err := f.svc.MarkAgentProviderSignedIn(context.Background(), work.ID, "human"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("API-key provider: %v", err)
	}
}

func TestSignIn_RejectedSignInRequeuesOnce(t *testing.T) {
	f, ft := newTesterFixture(t)
	p := f.signedIn(t, f.addSignIn(t, domain.AgentProviderClaude, "claude"))
	f.startWith(t, "wi_a", "", `{}`)

	// The first rejection of a sign-in requeues the item, which waits.
	f.die("wi_a", 77)
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1")
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingSignIn {
		t.Fatalf("info = %+v", info)
	}
	if msgs := f.noticesFor("wi_a"); len(msgs) != 1 || !strings.Contains(msgs[0], "needs a sign-in") || !strings.Contains(msgs[0], "workspace is kept") {
		t.Fatalf("notices = %q", msgs)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventAgentProviderSignInRequired] != 1 || n[domain.AuditEventAgentProviderKeyRejected] != 0 {
		t.Errorf("audits = %v", n)
	}

	// A new sign-in starts it again in the same workspace; its rejection is
	// about a new sign-in, so the item is requeued again.
	p = f.signedIn(t, p)
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_a")
	if s := f.spec(t, "wi_a"); !s.KeepWorkspace || s.AgentProviderGeneration != 2 {
		t.Fatalf("spec = %+v", s)
	}
	f.die("wi_a", 77)
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)
	if s := f.info(t, "wi_a").State; s != WorkerStateWaitingSignIn {
		t.Fatalf("state = %s", s)
	}

	// A passing test makes the same sign-in ready again. Another rejection of
	// it is a crash: one requeue per item and sign-in.
	ft.code = 0
	f.testProvider(t, p, "")
	f.wantStatus(t, p, domain.AgentProviderReady)
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_a", "wi_a")
	f.die("wi_a", 77)
	wantIDs(t, "queue", f.queued(t))
	wantIDs(t, "removals", f.l.teardowns, "keep:wi_a@http://n1", "keep:wi_a@http://n1", "wi_a@http://n1")
	if msgs := f.noticesFor("wi_a"); !strings.Contains(msgs[len(msgs)-1], "exit code 77") {
		t.Errorf("notices = %q", msgs)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventAgentProviderSignInRequired] != 2 {
		t.Errorf("audits = %v", n)
	}
}

func TestSignIn_ProviderTest(t *testing.T) {
	f, ft := newTesterFixture(t)
	if _, err := f.svc.SetAgentNetwork(context.Background(), domain.AgentNetwork{HTTPSProxy: "http://proxy:1"}, "human"); err != nil {
		t.Fatal(err)
	}
	p := f.addSignIn(t, domain.AgentProviderAntigravity, "agy")

	// Before anyone signed in, no isolated subfolders are mounted.
	ft.code = 77
	if res := f.testProvider(t, p, ""); res.Result != domain.ProviderTestSignInRejected {
		t.Fatalf("result = %+v", res)
	}
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)
	s := ft.specs[0]
	if s.Image != "acp" || s.AgentProvider != "agy" || s.SignIn == nil || s.SignIn.Volume != p.SignInVolumeName() || s.SignIn.Mount != "/state/gemini" || len(s.SignIn.IsolatedSubfolders) != 0 {
		t.Fatalf("spec = %+v, sign-in %+v", s, s.SignIn)
	}
	if want := map[string]string{"ADJUTANT_ACP_MODE": "agy", "AGY_CLI_MODEL": "model-agy", "ADJUTANT_LOCAL_MODE": "true", proxyFileVar: proxyFilePath}; !maps.Equal(s.Env, want) {
		t.Errorf("env = %v", s.Env)
	}
	if len(s.Secrets) != 1 || s.Secrets[0].Path != proxyFilePath {
		t.Errorf("secrets = %d", len(s.Secrets))
	}

	// A passing test makes it ready, and the next test mounts them.
	ft.code = 0
	f.testProvider(t, p, "")
	f.wantStatus(t, p, domain.AgentProviderReady)
	ft.code = 1
	f.testProvider(t, p, "")
	f.wantStatus(t, p, domain.AgentProviderReady)
	if si, _ := p.Kind.SignIn(); !slices.Equal(ft.specs[2].SignIn.IsolatedSubfolders, si.IsolatedSubfolders) {
		t.Errorf("sign-in = %+v", ft.specs[2].SignIn)
	}
	ft.code = 77
	f.testProvider(t, p, "")
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)

	f.svc.workers.defaults.Image = ""
	if _, err := f.svc.TestAgentProvider(context.Background(), p.ID, "", "human"); !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "--local-worker-image") {
		t.Errorf("no image: %v", err)
	}
}

// volumeLauncher keeps sign-in volumes for a fixture's launcher.
type volumeLauncher struct {
	domain.WorkerLauncher
	created, removed []string
	createErr        error
	inUse            bool
}

func (v *volumeLauncher) CreateSignInVolume(_ context.Context, providerID string, si domain.WorkerSignIn) error {
	if si.Volume != domain.SignInVolumePrefix+providerID || len(si.IsolatedSubfolders) != 0 {
		return errors.New("unexpected sign-in")
	}
	v.created = append(v.created, si.Volume+"@"+si.Mount)
	return v.createErr
}

func (v *volumeLauncher) CheckSignInVolumeUnused(context.Context, string) error {
	if v.inUse {
		return domain.ErrHasDependencies
	}
	return nil
}

func (v *volumeLauncher) RemoveSignInVolume(_ context.Context, volume string) error {
	v.removed = append(v.removed, volume)
	return nil
}

func TestSignIn_VolumeLifecycle(t *testing.T) {
	ctx := context.Background()
	f := newProviderFixture(t, `{}`)
	v := &volumeLauncher{WorkerLauncher: f.svc.workers.launcher}
	f.svc.workers.launcher = v

	key := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	p := f.addSignIn(t, domain.AgentProviderGitHubCopilot, "copilot")
	if !slices.Equal(v.created, []string{p.SignInVolumeName() + "@/state/copilot"}) {
		t.Errorf("created = %v", v.created)
	}
	// A name in use: the volume goes again.
	name, model := "copilot", "m"
	if _, err := f.svc.AddAgentProvider(ctx, domain.AgentProviderClaude, &domain.AgentProviderPatch{Name: &name, Model: &model}, "human"); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if len(v.created) != 2 || len(v.removed) != 1 || !strings.HasPrefix(v.created[1], v.removed[0]+"@") {
		t.Errorf("created = %v, removed = %v", v.created, v.removed)
	}
	// The volume cannot be created: no provider.
	v.createErr = errors.New("engine down")
	name = "claude"
	if _, err := f.svc.AddAgentProvider(ctx, domain.AgentProviderClaude, &domain.AgentProviderPatch{Name: &name, Model: &model}, "human"); err == nil {
		t.Fatal("added without a volume")
	}
	if list, _ := f.svc.ListAgentProviders(ctx); len(list) != 2 {
		t.Errorf("providers = %d", len(list))
	}
	v.removed = nil

	// In use: refused, and nothing removed.
	if _, err := f.svc.SetDefaultAgentProvider(ctx, p.ID, "human"); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.RemoveAgentProvider(ctx, key.ID, "human"); err != nil || len(v.removed) != 0 {
		t.Fatalf("API-key provider removed: %v, volumes %v", err, v.removed)
	}
	v.inUse = true
	if err := f.svc.RemoveAgentProvider(ctx, p.ID, "human"); !errors.Is(err, domain.ErrHasDependencies) || len(v.removed) != 0 {
		t.Fatalf("in use: %v, removed %v", err, v.removed)
	}
	f.wantStatus(t, p, domain.AgentProviderSignInRequired)
	v.inUse = false
	if err := f.svc.RemoveAgentProvider(ctx, p.ID, "human"); err != nil || !slices.Equal(v.removed, []string{p.SignInVolumeName()}) {
		t.Fatalf("remove: %v, removed %v", err, v.removed)
	}
}
