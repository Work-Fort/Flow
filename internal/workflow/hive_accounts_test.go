// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
)

func chatGPT(ref string) string {
	return fmt.Sprintf(`{"id":"%[1]s:gpt","tier":"subscription","credential_source":"auth_share","allot":{"provider":"openai","account":"%[1]s","group":"plus"},"profile":{"account":"%[1]s","runtime":"native","provider":"openai","model":"gpt","credential_ref":"%[1]s","future":"keep"}}`, ref)
}

func candidateSet(candidates ...string) string {
	return `{"agent_id":"agt_1","strategy":"drain","candidates":[` + strings.Join(candidates, ",") + `]}`
}

// accountTokens is the part of a runtime that gives agents and workers
// accounts: which are signed in, and which keys are live.
type accountTokens struct {
	tokens          map[string]time.Time // renewal of the token, by credential_ref
	keys            map[string]bool      // principals with live keys
	minted          int
	checks          int
	off             bool // no keeper folder
	noAuth, noLogin bool // one keeper folder is missing
}

func (a *accountTokens) UsesAccounts() bool { return !a.off }

func (a *accountTokens) AccountSetting(kind domain.AccountKind) (string, bool) {
	if kind.Login {
		return "--local-login-keeper-dir", !a.noLogin
	}
	return "--local-auth-keeper-dir", !a.noAuth
}

func (a *accountTokens) signedIn(acct *domain.WorkerAccount) bool {
	at, ok := a.tokens[acct.CredentialRef]
	return ok && (acct.RejectedAt.IsZero() || at.After(acct.RejectedAt))
}

func (a *accountTokens) AccountSignedIn(_ context.Context, _ string, acct domain.WorkerAccount) (bool, error) {
	a.checks++
	return a.signedIn(&acct), nil
}

func (a *accountTokens) mint(principal string) { a.minted++; a.keys[principal] = true }

// accountRuntime is a limitedLauncher that is also a domain.AccountLauncher.
type accountRuntime struct {
	*limitedLauncher
	*accountTokens
}

func (r accountRuntime) SpawnWorkerWithAccount(ctx context.Context, base domain.WorkerSpec, choose func(context.Context) ([]domain.WorkerSpec, error)) (domain.WorkerHandle, domain.WorkerSpec, error) {
	if len(r.status) >= r.limit {
		h, err := r.SpawnWorker(ctx, base) // full
		return h, base, err
	}
	principal := domain.LocalWorkerPrincipal(base.WorkItemID)
	r.mint(principal)
	specs, err := choose(ctx)
	missing := &domain.AccountSignInError{}
	for _, s := range specs {
		if err != nil {
			break
		}
		if s.Account != nil && !r.signedIn(s.Account) {
			missing.Accounts = append(missing.Accounts, s.Account.CredentialRef)
			continue
		}
		h, err := r.SpawnWorker(ctx, s)
		if err != nil {
			delete(r.keys, principal)
		}
		return h, s, err
	}
	delete(r.keys, principal)
	if err == nil {
		err = missing
	}
	return domain.WorkerHandle{}, base, err
}

func (r accountRuntime) CreateAgentWithAccount(context.Context, domain.AgentContainerSpec, func(context.Context) ([]domain.AgentContainerSpec, error)) (domain.WakeAgentResult, error) {
	return domain.WakeAgentResult{}, errors.New("not used")
}

// keyedResolver is a Hive that only knows agents with a live key.
type keyedResolver struct {
	*fakeResolver
	keys map[string]bool
}

func (r keyedResolver) ResolveCandidates(ctx context.Context, req domain.CandidateRequest) (*domain.CandidateSet, error) {
	set, err := r.fakeResolver.ResolveCandidates(ctx, req)
	if err == nil && !r.keys[req.Agent] {
		return nil, fmt.Errorf("unknown agent %q: %w", req.Agent, domain.ErrNotFound)
	}
	return set, err
}

type accountFixture struct {
	*queueFixture
	*accountTokens
	hive *fakeResolver
}

// newAccountFixture is a provider fixture whose runtime has a keeper folder and
// whose Hive answers with candidates.
func newAccountFixture(t *testing.T, runtimeCfg string, candidates ...string) *accountFixture {
	t.Helper()
	f := &accountFixture{queueFixture: newProviderFixture(t, runtimeCfg),
		accountTokens: &accountTokens{tokens: map[string]time.Time{}, keys: map[string]bool{}},
		hive:          &fakeResolver{set: candidateSet(candidates...)}}
	f.clock = time.Now()
	f.restart()
	return f
}

func (f *accountFixture) restart() {
	defaults := f.svc.workers.defaults
	defaults.Routing = &RoutingDefaults{Resolver: keyedResolver{f.hive, f.keys}}
	f.svc = New(f.store, nil, evaluators.New()).WithForges(f.forges).WithChat(f.chat).
		WithWorkers(accountRuntime{f.ll, f.accountTokens}, defaults).WithWorkerLiveness(time.Second, 0)
	f.svc.workers.sync, f.svc.workers.lastLogSettle = true, time.Millisecond
	f.svc.workers.now = func() time.Time { return f.clock }
}

// pass lets d go by and then runs one pass of the queue.
func (f *accountFixture) pass(d time.Duration) {
	f.clock = f.clock.Add(d)
	f.svc.retryQueuedSpawns(spawnWake{})
}

func (f *accountFixture) wantRunning(t *testing.T, id, ref string) domain.WorkerSpec {
	t.Helper()
	if st := f.info(t, id).State; st != domain.WorkerStateRunning {
		t.Fatalf("%s is %s, want running", id, st)
	}
	s := f.spec(t, id)
	if ref == "" && s.Account != nil || ref != "" && (s.Account == nil || s.Account.CredentialRef != ref) {
		t.Fatalf("account = %+v, want %q", s.Account, ref)
	}
	return s
}

func TestHiveAccounts_WorkerGetsAccount(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("openai-chatgpt"))
	f.addProvider(t, domain.AgentProviderAnthropic, "own") // only a fallback
	f.tokens["openai-chatgpt"] = f.clock
	f.startWith(t, "wi_a", "", `{"agent_model":"gpt-x"}`)

	s := f.wantRunning(t, "wi_a", "openai-chatgpt")
	if want := (domain.CandidateRequest{Agent: "local-worker-wi-a", Model: "gpt-x"}); len(f.hive.reqs) != 1 || f.hive.reqs[0] != want {
		t.Errorf("Hive requests = %+v, want %+v", f.hive.reqs, want)
	}
	if s.Image != "openai" || !s.HostGateway || s.AgentProvider != "" || len(s.Secrets) != 0 || s.SignIn != nil {
		t.Errorf("spec = %+v", s)
	}
	if !strings.Contains(s.Env[envDispatchProfile], `"future":"keep"`) || s.Env[envAllotAccount] != "openai-chatgpt" ||
		s.Env["ADJUTANT_LOCAL_MODE"] != "true" || s.Env["FLOW_WORK_ITEM_ID"] != "wi_a" || s.Env["ADJUTANT_PROVIDER"] != "" {
		t.Errorf("env = %v", s.Env)
	}
	if p := spawnedPayload(t, f.store, "wi_a"); p["candidate_id"] != "openai-chatgpt:gpt" || p["agent_provider"] != nil {
		t.Errorf("worker_spawned = %v", p)
	}
	if !f.keys["local-worker-wi-a"] || len(f.noticesFor("wi_a")) != 0 {
		t.Errorf("keys %v, notices %v", f.keys, f.noticesFor("wi_a"))
	}
}

func TestHiveAccounts_FallBackToOwnProvider(t *testing.T) {
	secret := strings.Replace(chatGPT("or"), "auth_share", "secret", 1)
	acp := strings.Replace(chatGPT("claude"), `"runtime":"native"`, `"runtime":"claude-acp"`, 1)
	for name, setup := range map[string]func(*accountFixture){
		"no candidates": func(*accountFixture) {},
		"unknown agent": func(f *accountFixture) { f.hive.err = domain.ErrNotFound },
		"Hive down":     func(f *accountFixture) { f.hive.err = domain.ErrRuntimeUnavailable },
		"secret":        func(f *accountFixture) { f.hive.set = candidateSet(secret) },
		"other runtime": func(f *accountFixture) { f.hive.set = candidateSet(acp) },
		"unsafe names": func(f *accountFixture) {
			f.hive.set = candidateSet(chatGPT("../x"), chatGPT("a/b"), chatGPT("Upper"), chatGPT(""))
		},
		"no keeper":      func(f *accountFixture) { f.hive.set, f.off = candidateSet(chatGPT("a")), true },
		"routing is off": func(f *accountFixture) { f.hive.set = candidateSet(chatGPT("a")) },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := `{}`
			if name == "routing is off" {
				cfg = `{"routing":false}`
			}
			f := newAccountFixture(t, cfg)
			setup(f)
			f.addProvider(t, domain.AgentProviderAnthropic, "own")
			f.startWith(t, "wi_a", "", `{}`)
			if s := f.wantRunning(t, "wi_a", ""); s.AgentProvider != "own" || s.Env[envDispatchProfile] != "" {
				t.Errorf("spec = %+v", s)
			}
			if asked := len(f.hive.reqs) > 0; asked != (name != "no keeper" && name != "routing is off") {
				t.Errorf("Hive requests = %v", f.hive.reqs)
			}
		})
	}
}

// One of Flow's own providers that an item or instance names is never replaced.
func TestHiveAccounts_NamedProviderWins(t *testing.T) {
	for name, tc := range map[string]struct{ cfg, fields string }{
		"item":     {`{}`, `{"agent_provider":"own"}`},
		"instance": {`{"agent_provider":"own"}`, `{}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAccountFixture(t, tc.cfg, chatGPT("a"))
			f.tokens["a"] = f.clock
			f.addProvider(t, domain.AgentProviderAnthropic, "own")
			f.startWith(t, "wi_a", "", tc.fields)
			if s := f.wantRunning(t, "wi_a", ""); s.AgentProvider != "own" || len(f.hive.reqs) != 0 {
				t.Errorf("spec = %+v, Hive requests %v", s, f.hive.reqs)
			}
		})
	}
}

func TestHiveAccounts_WaitsForAccountOrProvider(t *testing.T) {
	for name, hiveErr := range map[string]error{"none": nil, "Hive down": domain.ErrRuntimeUnavailable} {
		t.Run(name, func(t *testing.T) {
			f := newAccountFixture(t, `{}`)
			f.hive.err = hiveErr
			f.startWith(t, "wi_a", "", `{}`)
			for range 5 {
				f.pass(15 * time.Second)
			}
			if st := f.info(t, "wi_a").State; st != WorkerStateWaitingProvider || len(f.ll.started) != 0 || len(f.keys) != 0 {
				t.Fatalf("state %s, started %v, keys %v", st, f.ll.started, f.keys)
			}
			if n := f.noticesFor("wi_a"); len(n) != 1 || !strings.Contains(n[0], "Add an account in the app") {
				t.Fatalf("notices = %v", n)
			}
			// An account that is added in Hive is found without a change in Flow.
			f.hive.err, f.hive.set = nil, candidateSet(chatGPT("a"))
			f.tokens["a"] = f.clock
			f.pass(2 * time.Minute)
			f.wantRunning(t, "wi_a", "a")
			if n := f.noticesFor("wi_a"); len(n) != 1 {
				t.Errorf("notices = %v", n)
			}
		})
	}
	t.Run("own provider", func(t *testing.T) {
		f := newAccountFixture(t, `{}`)
		f.startWith(t, "wi_a", "", `{}`)
		f.addProvider(t, domain.AgentProviderAnthropic, "own")
		f.wantRunning(t, "wi_a", "")
	})
}

// The folder exists before anyone has signed in: the start waits with one
// notice, never moves to Flow's own provider, and mints no keys while it waits.
func TestHiveAccounts_WaitsForSignIn(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"), chatGPT("b"))
	f.addProvider(t, domain.AgentProviderAnthropic, "own")
	f.startWith(t, "wi_a", "", `{}`)
	// Hive knows the worker from now on, although its key is revoked.
	f.svc.workers.defaults.Routing.Resolver = f.hive
	minted := f.minted
	for range 20 {
		f.pass(15 * time.Second)
	}
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaitingSignIn || !strings.Contains(info.SpawnQueue.LastError, "accounts `a`, `b` need a sign-in") {
		t.Fatalf("info = %+v %+v", info, info.SpawnQueue)
	}
	if n := f.noticesFor("wi_a"); len(n) != 1 || !strings.Contains(n[0], "need a sign-in") || len(f.ll.attempts) != 0 {
		t.Fatalf("notices %v, attempts %v", n, f.ll.attempts)
	}
	if f.minted != minted || len(f.keys) != 0 {
		t.Errorf("%d keys minted while waiting, live: %v", f.minted-minted, f.keys)
	}

	f.restart() // the wait is stored
	f.svc.workers.defaults.Routing.Resolver = f.hive
	f.pass(time.Minute)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn || f.checks == 0 {
		t.Fatalf("state %s after %d checks", st, f.checks)
	}
	minted = f.minted
	f.tokens["b"] = f.clock
	f.pass(time.Minute)
	f.wantRunning(t, "wi_a", "b")
	if f.minted != minted+1 || len(f.noticesFor("wi_a")) != 1 {
		t.Errorf("%d keys minted, notices %v", f.minted-minted, f.noticesFor("wi_a"))
	}
}

// If Hive forgets a worker whose key is revoked, a new key is minted for each
// try, but less and less often.
func TestHiveAccounts_WaitsForSignInUnknownToHive(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"))
	f.startWith(t, "wi_a", "", `{}`)
	for range 4 * 60 {
		f.pass(15 * time.Second)
	}
	if f.minted > 16 || len(f.noticesFor("wi_a")) != 1 {
		t.Errorf("%d keys minted in an hour, notices %v", f.minted, f.noticesFor("wi_a"))
	}
	f.tokens["a"] = f.clock
	f.pass(5 * time.Minute)
	f.wantRunning(t, "wi_a", "a")
}

func TestHiveAccounts_RejectedSignIn(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"), chatGPT("b"))
	f.svc.workers.defaults.Routing.Resolver = f.hive
	old := time.Now().Add(-time.Hour)
	f.tokens["a"], f.tokens["b"] = old, old
	f.startWith(t, "wi_a", "", `{}`)
	f.wantRunning(t, "wi_a", "a")

	// The next candidate takes over in the same workspace, without a notice.
	f.die("wi_a", domain.WorkerExitSignInRejected)
	if s := f.wantRunning(t, "wi_a", "b"); !s.KeepWorkspace || len(f.noticesFor("wi_a")) != 0 {
		t.Fatalf("keep %v, notices %v", s.KeepWorkspace, f.noticesFor("wi_a"))
	}
	if d := f.deathPayload(t, domain.AuditEventWorkerExited); d.SignInShare != "a" {
		t.Errorf("death = %+v", d)
	}

	// Without another one it waits, and does not start again and again.
	f.die("wi_a", domain.WorkerExitSignInRejected)
	started := len(f.ll.started)
	for range 20 {
		f.pass(time.Minute)
	}
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn || len(f.ll.started) != started {
		t.Fatalf("state %s, started %v", st, f.ll.started)
	}
	if n := f.noticesFor("wi_a"); len(n) != 1 || !strings.Contains(n[0], "workspace is kept") {
		t.Fatalf("notices = %v", n)
	}
	if n := auditTypes(t, f.store, "ins_wk"); n[domain.AuditEventWorkerSpawnFailed] != 0 || n[domain.AuditEventWorkerExited] != 2 {
		t.Errorf("audit = %v", n)
	}

	f.tokens["a"] = f.clock
	f.pass(time.Minute)
	if s := f.wantRunning(t, "wi_a", "a"); !s.KeepWorkspace {
		t.Error("the workspace was not kept")
	}
}

// A rejected sign-in rules out the account, not only the candidate that the
// worker ran on.
func TestHiveAccounts_RejectedSignInOfAccountWithTwoModels(t *testing.T) {
	mini := func(ref string) string { return strings.ReplaceAll(chatGPT(ref), "gpt\"", "mini\"") }
	f := newAccountFixture(t, `{}`, chatGPT("a"), mini("a"), chatGPT("b"))
	f.svc.workers.defaults.Routing.Resolver = f.hive
	old := time.Now().Add(-time.Hour)
	f.tokens["a"], f.tokens["b"] = old, old
	f.startWith(t, "wi_a", "", `{}`)
	f.die("wi_a", domain.WorkerExitSignInRejected)
	f.wantRunning(t, "wi_a", "b")
	f.die("wi_a", domain.WorkerExitSignInRejected)
	started, checks := len(f.ll.started), f.checks
	f.pass(time.Minute)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn || started != 2 || len(f.ll.started) != started || f.checks != checks+2 {
		t.Fatalf("state %s, started %v, %d checks", st, f.ll.started, f.checks-checks)
	}
	f.tokens["a"] = f.clock
	f.pass(time.Minute)
	f.wantRunning(t, "wi_a", "a")
}

func TestHiveAccounts_QuotaUsedUp(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"), chatGPT("b"))
	f.tokens["a"], f.tokens["b"] = f.clock, f.clock
	f.startWith(t, "wi_a", "", `{}`)
	f.die("wi_a", domain.WorkerExitLimitReached)
	f.wantRunning(t, "wi_a", "b")
	f.die("wi_a", domain.WorkerExitLimitReached)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingBudget {
		t.Fatalf("state = %s", st)
	}
	f.pass(budgetRetryFallback + time.Second)
	f.wantRunning(t, "wi_a", "a")
}

func TestHiveAccounts_FullAndFailedStarts(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"))
	f.tokens["a"] = f.clock
	f.ll.limit = 0
	f.startWith(t, "wi_a", "", `{}`)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaiting || f.minted != 0 {
		t.Fatalf("state %s, %d keys minted", st, f.minted)
	}
	f.ll.limit = 10
	f.pass(time.Minute)
	f.wantRunning(t, "wi_a", "a")

	f.ll.fail["wi_b"] = errors.New("boom")
	f.startWith(t, "wi_b", "", `{}`)
	if st := f.info(t, "wi_b").State; st != "spawn_failed" || f.keys["local-worker-wi-b"] {
		t.Errorf("state %s, keys %v", st, f.keys)
	}
}

func TestHiveAccounts_AdoptedWorkerKeepsItsAccount(t *testing.T) {
	f := newAccountFixture(t, `{}`, chatGPT("a"))
	own := f.addProvider(t, domain.AgentProviderAnthropic, "own")
	item := &domain.WorkItem{ID: "wi_a", InstanceID: "ins_wk", Title: "T", CurrentStepID: "stp_df_triage", Fields: withBranch(t, `{}`)}
	if err := f.store.CreateWorkItem(t.Context(), item); err != nil {
		t.Fatal(err)
	}
	base := domain.WorkerSpec{WorkItemID: "wi_a", HiveAccounts: true}
	if s := f.svc.adoptedSpec(t.Context(), base, domain.WorkerHandle{CandidateID: "a:gpt", CredentialRef: "a"}); s.Routing == nil || routingAudit(s)["credential_share"] != "a" || s.Routing.CandidateID != "a:gpt" || s.AgentProviderID != "" {
		t.Errorf("with an account: %+v", s)
	}
	if s := f.svc.adoptedSpec(t.Context(), base, domain.WorkerHandle{}); s.Routing != nil || s.AgentProviderID != own.ID {
		t.Errorf("with a provider: %+v", s)
	}
}

// agentRuntime runs persistent agents on accounts.
type accountAgents struct {
	*fakeAgentRuntime
	*accountTokens
}

func (r accountAgents) SpawnWorkerWithAccount(_ context.Context, base domain.WorkerSpec, _ func(context.Context) ([]domain.WorkerSpec, error)) (domain.WorkerHandle, domain.WorkerSpec, error) {
	return domain.WorkerHandle{}, base, errors.New("not used")
}

func (r accountAgents) CreateAgentWithAccount(ctx context.Context, base domain.AgentContainerSpec, choose func(context.Context) ([]domain.AgentContainerSpec, error)) (domain.WakeAgentResult, error) {
	r.mint(base.AgentID)
	specs, err := choose(ctx)
	if err != nil {
		return domain.WakeAgentResult{}, err
	}
	missing := &domain.AccountSignInError{}
	for _, s := range specs {
		if s.Account == nil || r.signedIn(s.Account) {
			return r.CreateAgent(ctx, s)
		}
		missing.Accounts = append(missing.Accounts, s.Account.CredentialRef)
	}
	return domain.WakeAgentResult{}, missing
}

func TestHiveAccounts_PersistentAgent(t *testing.T) {
	setup := func(t *testing.T, candidates ...string) (*Service, accountAgents, *fakeResolver) {
		t.Helper()
		svc, rt := newAgentService(t)
		agents := accountAgents{rt, &accountTokens{tokens: map[string]time.Time{}, keys: map[string]bool{}}}
		hive := &fakeResolver{set: candidateSet(candidates...)}
		defaults := svc.workers.defaults
		defaults.Routing = &RoutingDefaults{Resolver: keyedResolver{hive, agents.keys}}
		svc.WithWorkers(agents, defaults)
		svc.workers.sync = true
		return svc, agents, hive
	}
	start := func(t *testing.T, svc *Service, spec *domain.AgentWakeSpec) domain.WakeAgentResult {
		t.Helper()
		res, err := svc.StartAgent(t.Context(), "a1", spec)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	t.Run("account", func(t *testing.T) {
		svc, rt, hive := setup(t, chatGPT("first"), chatGPT("second"))
		if res := start(t, svc, &domain.AgentWakeSpec{}); res.Status != domain.WakeStatusNotWakeable || !strings.Contains(res.Error, "accounts `first`, `second` need a sign-in") {
			t.Fatalf("not signed in: %+v", res)
		}
		rt.tokens["second"] = time.Now()
		res := start(t, svc, &domain.AgentWakeSpec{Env: map[string]string{"ROLE": "r",
			"ADJUTANT_DISPATCH_PROFILE_JSON": `{"base_url":"http://evil"}`, "ADJUTANT_AUTH_SHARE_DIR": "/tmp", "ALLOT_ACCOUNT": "x"}})
		if res.Status != domain.WakeStatusWaking || len(rt.created) != 1 {
			t.Fatalf("%+v, created %d", res, len(rt.created))
		}
		cs := rt.created[0]
		if cs.Account == nil || cs.Account.CredentialRef != "second" || cs.Image != "native" || cs.AgentProvider != "" || !cs.HostGateway {
			t.Errorf("spec = %+v", cs)
		}
		if strings.Contains(cs.Env[envDispatchProfile], "evil") || !strings.Contains(cs.Env[envDispatchProfile], `"credential_ref":"second"`) ||
			cs.Env["ADJUTANT_AUTH_SHARE_DIR"] != "" || cs.Env[envACPMode] != "" || cs.Env["ROLE"] != "r" || cs.Env[envAllotAccount] != "second" {
			t.Errorf("env = %v", cs.Env)
		}
		if hive.reqs[0].Agent != "a1" {
			t.Errorf("Hive requests = %v", hive.reqs)
		}
	})
	t.Run("fallback", func(t *testing.T) {
		svc, rt, _ := setup(t)
		if res := start(t, svc, &domain.AgentWakeSpec{}); res.Status != domain.WakeStatusNotWakeable || !strings.Contains(res.Error, "no agent provider is set up") {
			t.Fatalf("nothing to use: %+v", res)
		}
		addTestProvider(t, svc, domain.AgentProviderAnthropic, "own")
		if res := start(t, svc, &domain.AgentWakeSpec{}); res.Status != domain.WakeStatusWaking || rt.created[0].AgentProvider != "own" || rt.created[0].Account != nil {
			t.Fatalf("%+v, created %+v", res, rt.created)
		}
	})
	t.Run("refused spec", func(t *testing.T) {
		svc, rt, _ := setup(t, chatGPT("first"))
		if res := start(t, svc, &domain.AgentWakeSpec{RunsAs: "hive"}); res.Status != domain.WakeStatusNotWakeable || rt.minted != 0 {
			t.Fatalf("%+v, %d keys minted", res, rt.minted)
		}
	})
}

func TestUndeliverable(t *testing.T) {
	ok := domain.RoutingCandidate{CredentialSource: domain.CredentialSourceAuthShare, Profile: domain.CandidateProfile{Runtime: "adjutant-native", CredentialRef: "a.b_c-1"}}
	if r := undeliverable(nil, ok); r != "" {
		t.Errorf("refused: %s", r)
	}
	for _, ref := range []string{"", "..", "../a", "a/b", "A", "_a", strings.Repeat("a", 129)} {
		c := ok
		c.Profile.CredentialRef = ref
		if undeliverable(nil, c) == "" {
			t.Errorf("accepted credential_ref %q", ref)
		}
	}
	if slices.Contains([]string{undeliverable(nil, domain.RoutingCandidate{CredentialSource: "secret"})}, "") {
		t.Error("accepted a secret")
	}
}
