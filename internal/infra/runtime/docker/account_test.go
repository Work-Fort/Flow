// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	testKeeperDir = "/home/kaz/.local/state/workfort/auth-keeper"
	testLoginDir  = "/home/kaz/.local/state/workfort/login-keeper"
)

// accountFixture is a driver with a keeper folder, and the events that show in
// which order keys, choices and containers come.
type accountFixture struct {
	f          *fakeEngine
	d          *Driver
	flow, hive *fakeMinter
}

func newAccountFixture(t *testing.T) *accountFixture {
	t.Helper()
	f, sock := newFakeEngine(t)
	f.host = map[string]*fileStat{}
	x := &accountFixture{f: f, flow: newFakeMinter("flow"), hive: newFakeMinter("hive")}
	x.d = newTestDriver(t, sock, func(c *Config) {
		c.Minters, c.AuthKeeperDir, c.LoginKeeperDir = []KeyMinter{x.flow, x.hive}, testKeeperDir, testLoginDir
	})
	return x
}

func (x *accountFixture) signIn(ref string, at time.Time) {
	x.f.set(func() { x.f.host[testKeeperDir+"/"+ref] = &fileStat{Size: 10, Mtime: at} })
}

// loginSignIn signs in a login account with the file of its kind.
func (x *accountFixture) loginSignIn(ref, harness string, at time.Time) {
	kind, _ := domain.AccountKindByHarness(harness)
	x.f.set(func() {
		x.f.host[testLoginDir+"/"+ref] = &fileStat{Size: 10, Mtime: at}
		x.f.hostFile = map[string]string{testLoginDir + "/" + ref: kind.File}
	})
}

func loginSpec(ref, harness string) domain.WorkerSpec {
	s := accountSpec(ref)
	s.Account.Harness = harness
	return s
}

func accountSpec(ref string) domain.WorkerSpec {
	s := testSpec()
	s.Image, s.Account = testImage, &domain.WorkerAccount{CandidateID: ref + ":m", CredentialRef: ref}
	return s
}

func chooseSpecs(specs ...domain.WorkerSpec) func(context.Context) ([]domain.WorkerSpec, error) {
	return func(context.Context) ([]domain.WorkerSpec, error) { return specs, nil }
}

func (x *accountFixture) wantNothingLeft(t *testing.T) {
	t.Helper()
	if len(x.f.containers) != 0 || len(x.f.volumes) != 0 || len(x.flow.live) != 0 || len(x.hive.live) != 0 {
		t.Errorf("left behind: containers %v, volumes %v, keys %v %v", x.f.containers, x.f.volumes, x.flow.live, x.hive.live)
	}
}

func TestSpawnWithAccount(t *testing.T) {
	x := newAccountFixture(t)
	x.signIn("openai-chatgpt", time.Now())
	h, used, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), func(context.Context) ([]domain.WorkerSpec, error) {
		// Hive only knows the worker once its key was minted.
		if x.hive.live[testPrincipal] != 1 || x.f.called("POST /containers/create") {
			t.Errorf("chosen before the key was minted, or after the container was created: %v", x.f.calls)
		}
		return []domain.WorkerSpec{accountSpec("openai-chatgpt")}, nil
	})
	if err != nil || used.Account == nil || h.VMID != "cid1" {
		t.Fatalf("handle %+v, spec %+v, %v", h, used, err)
	}
	c := x.f.containers[testContainer]
	if c.status != "running" || c.body.Labels[labelCandidate] != "openai-chatgpt:m" || !slices.Equal(x.hive.runtimes, []string{runtimeNative}) {
		t.Errorf("status %s, labels %v, runtimes %v", c.status, c.body.Labels, x.hive.runtimes)
	}
	var binds []mount
	for _, m := range c.body.HostConfig.Mounts {
		if m.Type != "volume" {
			binds = append(binds, m)
		}
	}
	want := mount{Type: "bind", Source: testKeeperDir + "/openai-chatgpt", Target: "/run/workfort-auth/openai-chatgpt", ReadOnly: true}
	if !slices.Equal(binds, []mount{want}) {
		t.Errorf("binds = %+v, want only %+v", binds, want)
	}
	// Either would make the engine create a missing folder.
	if strings.Contains(c.raw, `"Binds"`) || strings.Contains(c.raw, "CreateMountpoint") {
		t.Errorf("container = %s", c.raw)
	}
	if files := archiveNames(t, c.archive); files["run/workfort/keys/hive"] != "secret-hive-1" {
		t.Errorf("files = %v", files)
	}

	// A running worker is returned with its account, and nothing is chosen.
	h, used, err = x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), func(context.Context) ([]domain.WorkerSpec, error) {
		t.Error("chosen again")
		return nil, nil
	})
	if err != nil || h.CandidateID != "openai-chatgpt:m" || h.CredentialRef != "openai-chatgpt" || used.Account != nil || x.hive.minted != 1 {
		t.Errorf("running worker: %+v, %+v, %v", h, used, err)
	}
}

func TestSpawnWithAccount_NextCandidate(t *testing.T) {
	now := time.Now()
	for name, setup := range map[string]func(*accountFixture, *domain.WorkerSpec){
		"no token": func(x *accountFixture, _ *domain.WorkerSpec) { x.f.host[testKeeperDir+"/first"] = nil },
		"empty token": func(x *accountFixture, _ *domain.WorkerSpec) {
			x.f.host[testKeeperDir+"/first"] = &fileStat{Mtime: now}
		},
		"no folder":       func(*accountFixture, *domain.WorkerSpec) {},
		"no folder, late": func(x *accountFixture, _ *domain.WorkerSpec) { x.f.lateBinds = true },
		"rejected token":  func(x *accountFixture, s *domain.WorkerSpec) { x.signIn("first", now); s.Account.RejectedAt = now },
		"rejected, unsure": func(x *accountFixture, s *domain.WorkerSpec) {
			s.Account.RejectedAt = now
			x.f.host[testKeeperDir+"/first"] = nil
			x.f.fail["HEAD /containers/cid1"] = 500
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			first, second := accountSpec("first"), accountSpec("second")
			setup(x, &first)
			x.signIn("second", now)
			_, used, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(first, second))
			if err != nil || used.Account.CredentialRef != "second" {
				t.Fatalf("used %+v, %v", used.Account, err)
			}
			if got := mountsOf(x.f.containers[testContainer]); slices.Contains(got, testKeeperDir+"/first:/run/workfort-auth/first:ro") || !slices.Contains(got, testKeeperDir+"/second:/run/workfort-auth/second:ro") || x.hive.minted != 1 {
				t.Errorf("mounts %v, %d keys minted", got, x.hive.minted)
			}
		})
		t.Run(name+", no other", func(t *testing.T) {
			x := newAccountFixture(t)
			first := accountSpec("first")
			setup(x, &first)
			_, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(first))
			var signIn *domain.AccountSignInError
			if !errors.As(err, &signIn) || err.Error() != "account `first` needs a sign-in" {
				t.Fatalf("err = %v", err)
			}
			x.wantNothingLeft(t)
		})
	}
}

// A token that was renewed after it was rejected is tried again, and so is an
// account when the engine cannot look at the token.
func TestSpawnWithAccount_TriesWhenItMayWork(t *testing.T) {
	x := newAccountFixture(t)
	spec := accountSpec("first")
	spec.Account.RejectedAt = time.Now()
	x.signIn("first", time.Now().Add(time.Minute))
	if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec)); err != nil {
		t.Errorf("renewed token: %v", err)
	}
	x = newAccountFixture(t)
	x.signIn("first", time.Now())
	x.f.fail["HEAD /containers/cid1"] = 500
	if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(accountSpec("first"))); err != nil {
		t.Errorf("engine cannot say: %v", err)
	}
}

func TestSpawnWithAccount_RollsBack(t *testing.T) {
	refused := errors.New("no account")
	for name, tc := range map[string]struct {
		fail   string
		choose func(context.Context) ([]domain.WorkerSpec, error)
		want   error
	}{
		"choice":    {"", func(context.Context) ([]domain.WorkerSpec, error) { return nil, refused }, refused},
		"no choice": {"", chooseSpecs(), domain.ErrValidation},
		"create":    {"POST /containers/create", chooseSpecs(accountSpec("first")), domain.ErrRuntimeUnavailable},
		"start":     {"POST /containers/cid1/start", chooseSpecs(accountSpec("first")), domain.ErrRuntimeUnavailable},
		"bad name":  {"", chooseSpecs(accountSpec("../first")), domain.ErrValidation},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			x.signIn("first", time.Now())
			if tc.fail != "" {
				x.f.fail[tc.fail] = 500
			}
			if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), tc.choose); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if x.hive.minted != 1 {
				t.Errorf("%d keys minted", x.hive.minted)
			}
			x.wantNothingLeft(t)
		})
	}
}

// Hive must learn the runtime that is really used when the choice is one of
// Flow's own sign-in providers.
func TestSpawnWithAccount_FallbackRuntime(t *testing.T) {
	x := newAccountFixture(t)
	if _, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(signInSpec())); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(x.hive.runtimes, []string{runtimeNative, runtimeACP}) || x.hive.live[testPrincipal] != 1 {
		t.Errorf("runtimes %v, live keys %v", x.hive.runtimes, x.hive.live)
	}
	if files := archiveNames(t, x.f.containers[testContainer].archive); files["run/workfort/keys/hive"] != "secret-hive-2" {
		t.Errorf("the worker got a revoked key: %v", files)
	}
}

func TestAccountValidation(t *testing.T) {
	for _, ref := range []string{"", ".", "..", "../x", "a/b", "/etc", "Upper", "-a", ".hidden", "a b", "a\n", strings.Repeat("a", 129)} {
		x := newAccountFixture(t)
		if _, err := x.d.SpawnWorker(t.Context(), accountSpec(ref)); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("credential_ref %q: %v", ref, err)
		}
		if _, err := x.d.AccountSignedIn(t.Context(), testImage, domain.WorkerAccount{CredentialRef: ref}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("check of credential_ref %q: %v", ref, err)
		}
		if len(x.f.calls) != 0 {
			t.Errorf("credential_ref %q reached the engine: %v", ref, x.f.calls)
		}
	}
	_, sock := newFakeEngine(t)
	if _, err := newTestDriver(t, sock, nil).SpawnWorker(t.Context(), accountSpec("a")); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("without a keeper folder: %v", err)
	}
	for _, dir := range []string{"relative", "/", "/a/../b", "/a/"} {
		if _, err := New(Config{MaxWorkers: 1, AuthKeeperDir: dir}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("keeper folder %q: %v", dir, err)
		}
	}
}

// Nothing else of the host is ever mounted, whatever a container's body says.
func TestCreateContainerRefusesOtherBinds(t *testing.T) {
	x := newAccountFixture(t)
	good := x.d.accountMount(&domain.WorkerAccount{CredentialRef: "a"})
	for name, change := range map[string]func(*mount){
		"writable":      func(m *mount) { m.ReadOnly = false },
		"whole folder":  func(m *mount) { m.Source = testKeeperDir },
		"elsewhere":     func(m *mount) { m.Source = "/etc/a" },
		"other target":  func(m *mount) { m.Target = "/workspace" },
		"not a bind":    func(m *mount) { m.Type = "npipe" },
		"deeper folder": func(m *mount) { m.Source = testKeeperDir + "/b/a" },
	} {
		m := good
		change(&m)
		if _, err := x.d.createContainer(t.Context(), "c", createContainerBody{HostConfig: hostConfig{Mounts: []mount{m}}}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(x.f.calls) != 0 {
		t.Errorf("calls = %v", x.f.calls)
	}
}

// An account with two models is tried, and named, once.
func TestSpawnWithAccount_TwoModels(t *testing.T) {
	x := newAccountFixture(t)
	x.f.host[testKeeperDir+"/a"] = nil
	other := accountSpec("a")
	other.Account.CandidateID = "a:mini"
	_, _, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(accountSpec("a"), other))
	var signIn *domain.AccountSignInError
	if !errors.As(err, &signIn) || !slices.Equal(signIn.Accounts, []string{"a"}) {
		t.Fatalf("err = %v", err)
	}
	creates := 0
	for _, c := range x.f.calls {
		if strings.HasPrefix(c, "POST /containers/create") {
			creates++
		}
	}
	if creates != 1 {
		t.Errorf("%d containers created: %v", creates, x.f.calls)
	}
	x.wantNothingLeft(t)
}

func TestAccountSignedIn(t *testing.T) {
	x := newAccountFixture(t)
	account := domain.WorkerAccount{CredentialRef: "a"}
	check := func(want bool) {
		t.Helper()
		if got, err := x.d.AccountSignedIn(t.Context(), testImage, account); err != nil || got != want {
			t.Errorf("signed in = %v, %v; want %v", got, err, want)
		}
		if len(x.f.containers) != 0 || x.f.called("POST /containers/cid1/start") {
			t.Errorf("containers %v, calls %v", x.f.containers, x.f.calls)
		}
	}
	check(false)
	x.f.set(func() { x.f.host[testKeeperDir+"/a"] = nil })
	check(false)
	now := time.Now()
	x.signIn("a", now)
	check(true)
	account.RejectedAt = now
	check(false)
	x.signIn("a", now.Add(time.Second))
	check(true)
	x.f.set(func() { x.f.fail["POST /containers/create"] = 500 })
	if ok, err := x.d.AccountSignedIn(t.Context(), testImage, account); ok || !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("engine down: %v, %v", ok, err)
	}
}

func TestCreateAgentWithAccount(t *testing.T) {
	x := newAccountFixture(t)
	spec := testAgentSpec()
	spec.Secrets, spec.Account = nil, &domain.WorkerAccount{CandidateID: "a:m", CredentialRef: "a"}
	create := func() (domain.WakeAgentResult, error) {
		return x.d.CreateAgentWithAccount(t.Context(), testAgentSpec(), func(context.Context) ([]domain.AgentContainerSpec, error) {
			if x.hive.live["onboarding"] != 1 {
				t.Error("chosen before the key was minted")
			}
			return []domain.AgentContainerSpec{spec}, nil
		})
	}
	var signIn *domain.AccountSignInError
	if _, err := create(); !errors.As(err, &signIn) {
		t.Fatalf("not signed in: %v", err)
	}
	if len(x.f.containers) != 0 || len(x.hive.live) != 0 || x.f.called("POST /containers/cid1/start") {
		t.Errorf("containers %v, keys %v", x.f.containers, x.hive.live)
	}
	x.signIn("a", time.Now())
	res, err := create()
	if err != nil || res.Status != domain.WakeStatusWaking {
		t.Fatalf("res %+v, %v", res, err)
	}
	if got := mountsOf(x.f.containers["workfort-agent-onboarding"]); !slices.Contains(got, testKeeperDir+"/a:/run/workfort-auth/a:ro") {
		t.Errorf("mounts = %v", got)
	}
	// The container is reused from then on.
	if res, err := create(); err != nil || res.Status != domain.WakeStatusAlreadyRunning || x.hive.minted != 2 {
		t.Errorf("again: %+v, %v, %d keys", res, err, x.hive.minted)
	}
}

var loginHarnesses = []string{"agy", "claude-agent-acp", "copilot"}

func TestSpawnWithLoginAccount(t *testing.T) {
	for _, harness := range loginHarnesses {
		t.Run(harness, func(t *testing.T) {
			x := newAccountFixture(t)
			spec := loginSpec("l1", harness)
			_, used, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec))
			var signIn *domain.AccountSignInError
			if !errors.As(err, &signIn) {
				t.Fatalf("not signed in: %v", err)
			}
			x.wantNothingLeft(t)

			// A file of another kind, or in the other keeper's folder, is no sign-in.
			x.f.set(func() { x.f.host[testLoginDir+"/l1"] = &fileStat{Size: 1, Mtime: time.Now()} }) // access-token
			x.signIn("l1", time.Now())
			if _, _, err = x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec)); !errors.As(err, &signIn) {
				t.Fatalf("wrong file: %v", err)
			}

			x.loginSignIn("l1", harness, time.Now())
			h, used, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(spec))
			if err != nil || used.Account.Harness != harness {
				t.Fatalf("%+v, %+v, %v", h, used, err)
			}
			if !slices.Equal(x.hive.runtimes[len(x.hive.runtimes)-2:], []string{runtimeNative, runtimeACP}) || x.hive.live[testPrincipal] != 1 {
				t.Errorf("runtimes %v, live %v", x.hive.runtimes, x.hive.live)
			}
			var binds []mount
			for _, m := range x.f.containers[testContainer].body.HostConfig.Mounts {
				if m.Type != "volume" {
					binds = append(binds, m)
				}
			}
			want := mount{Type: "bind", Source: testLoginDir + "/l1", Target: "/run/workfort-auth/l1", ReadOnly: true}
			if !slices.Equal(binds, []mount{want}) {
				t.Errorf("binds = %+v, want only %+v", binds, want)
			}
			// A rejected sign-in is only worth another try with a newer file.
			ok, err := x.d.AccountSignedIn(t.Context(), testImage, domain.WorkerAccount{CredentialRef: "l1", Harness: harness, RejectedAt: time.Now().Add(time.Hour)})
			if ok || err != nil {
				t.Errorf("rejected later than the file: %v, %v", ok, err)
			}
			if ok, err = x.d.AccountSignedIn(t.Context(), testImage, domain.WorkerAccount{CredentialRef: "l1", Harness: harness}); !ok || err != nil {
				t.Errorf("signed in: %v, %v", ok, err)
			}
		})
	}
}

// A Copilot account's sign-in is github-token in its folder below the login
// keeper's folder; without that file, or with another kind's, it is not signed in.
func TestCopilotAccountSignedIn(t *testing.T) {
	x := newAccountFixture(t)
	account := domain.WorkerAccount{CredentialRef: "work", Harness: "copilot"}
	signedIn := func() bool {
		t.Helper()
		ok, err := x.d.AccountSignedIn(t.Context(), testImage, account)
		if err != nil {
			t.Fatalf("AccountSignedIn: %v", err)
		}
		return ok
	}
	if kind, ok := domain.AccountKindByHarness("copilot"); !ok || kind.File != "github-token" || !kind.Login {
		t.Fatalf("kind = %+v, %v", kind, ok)
	}
	if flag, set := x.d.AccountSetting(domain.AccountKind{Harness: "copilot", File: "github-token", Login: true}); flag != "--local-login-keeper-dir" || !set {
		t.Errorf("setting %s %v", flag, set)
	}
	if signedIn() {
		t.Error("signed in without a file")
	}
	for name, file := range map[string]string{"access-token": "access-token", "claude's": ".credentials.json"} {
		x.f.set(func() {
			x.f.host[testLoginDir+"/work"] = &fileStat{Size: 10, Mtime: time.Now()}
			x.f.hostFile = map[string]string{testLoginDir + "/work": file}
		})
		if signedIn() {
			t.Errorf("signed in with %s file", name)
		}
	}
	x.f.set(func() { x.f.host[testLoginDir+"/work"] = nil })
	x.loginSignIn("work", "copilot", time.Now())
	if !signedIn() {
		t.Error("not signed in with github-token")
	}
	if m := x.d.accountMount(&account); m.Source != testLoginDir+"/work" || m.Target != "/run/workfort-auth/work" || !m.ReadOnly {
		t.Errorf("mount = %+v", m)
	}
}

// Several accounts of different kinds: each runtime gets keys of its own, and
// the last one's keys are the only ones left.
func TestSpawnWithAccount_MixedKinds(t *testing.T) {
	for name, order := range map[string][]domain.WorkerSpec{
		"native first": {accountSpec("n"), loginSpec("l", "agy")},
		"login first":  {loginSpec("l", "agy"), accountSpec("n")},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			if name == "native first" {
				x.loginSignIn("l", "agy", time.Now()) // n needs a sign-in
			} else {
				x.signIn("n", time.Now())
			}
			_, used, err := x.d.SpawnWorkerWithAccount(t.Context(), testSpec(), chooseSpecs(order...))
			if err != nil {
				t.Fatal(err)
			}
			wantRuntime := runtimeNative
			if used.Account.Harness != "" {
				wantRuntime = runtimeACP
			}
			if got := x.hive.runtimes[len(x.hive.runtimes)-1]; got != wantRuntime || x.hive.live[testPrincipal] != 1 {
				t.Errorf("runtimes %v, live %v, want last %s", x.hive.runtimes, x.hive.live, wantRuntime)
			}
		})
	}
}

func TestLoginAccountNeedsItsKeeper(t *testing.T) {
	for name, set := range map[string]func(*Config){
		"no login keeper": func(c *Config) { c.AuthKeeperDir = testKeeperDir },
		"no auth keeper":  func(c *Config) { c.LoginKeeperDir = testLoginDir },
	} {
		t.Run(name, func(t *testing.T) {
			_, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, set)
			native, login := accountSpec("a"), loginSpec("a", "agy")
			wantNative, wantLogin := name == "no login keeper", name == "no auth keeper"
			for _, tc := range []struct {
				spec domain.WorkerSpec
				ok   bool
			}{{native, wantNative}, {login, wantLogin}} {
				err := d.checkSpec(tc.spec)
				if tc.ok != (err == nil) || (err != nil && (!errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "-keeper-dir"))) {
					t.Errorf("%+v: %v", tc.spec.Account, err)
				}
			}
			flag, set := d.AccountSetting(domain.AccountKind{Login: true})
			if flag != "--local-login-keeper-dir" || set != wantLogin || !d.UsesAccounts() {
				t.Errorf("setting %s %v", flag, set)
			}
		})
	}
	_, sock := newFakeEngine(t)
	if d := newTestDriver(t, sock, nil); d.UsesAccounts() {
		t.Error("uses accounts without a keeper")
	}
	bad := loginSpec("a", "codex-acp")
	if err := newAccountFixture(t).d.checkSpec(bad); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("unknown harness: %v", err)
	}
}

func TestKeeperDirs(t *testing.T) {
	for _, tc := range []struct {
		auth, login string
		ok          bool
	}{
		{"", "", true}, {"/a/keeper", "", true}, {"", "/a/keeper", true},
		{"/a/keeper", "/a/keeper2", true}, {"/a/keeper2", "/a/keeper", true}, {"/a/x", "/a/y", true},
		{"/a/keeper", "/a/keeper", false}, {"/a/keeper", "/a/keeper/login", false}, {"/a/keeper/auth", "/a/keeper", false},
		{"/a", "/a/b/c", false}, {"/a/keeper", "relative", false}, {"/a/keeper/", "/b", false},
	} {
		_, err := New(Config{MaxWorkers: 1, AuthKeeperDir: tc.auth, LoginKeeperDir: tc.login})
		if (err == nil) != tc.ok || (err != nil && !errors.Is(err, domain.ErrValidation)) {
			t.Errorf("%q, %q: %v", tc.auth, tc.login, err)
		}
	}
}

// Nothing but one account's folder, directly below the parent for its kind.
func TestCreateContainerRefusesOtherBinds_TwoKeepers(t *testing.T) {
	x := newAccountFixture(t)
	for name, m := range map[string]mount{
		"auth folder":  {Type: "bind", Source: testKeeperDir + "/a", Target: "/run/workfort-auth/a", ReadOnly: true},
		"login folder": {Type: "bind", Source: testLoginDir + "/a", Target: "/run/workfort-auth/a", ReadOnly: true},
	} {
		if err := x.d.checkBinds([]mount{m}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, m := range map[string]mount{
		"login parent":      {Type: "bind", Source: testLoginDir, Target: "/run/workfort-auth/login-keeper", ReadOnly: true},
		"deeper login":      {Type: "bind", Source: testLoginDir + "/b/a", Target: "/run/workfort-auth/a", ReadOnly: true},
		"writable login":    {Type: "bind", Source: testLoginDir + "/a", Target: "/run/workfort-auth/a"},
		"sibling of keeper": {Type: "bind", Source: testLoginDir + "2/a", Target: "/run/workfort-auth/a", ReadOnly: true},
		"file in folder":    {Type: "bind", Source: testLoginDir + "/a/.credentials.json", Target: "/run/workfort-auth/a/.credentials.json", ReadOnly: true},
		"wrong target":      {Type: "bind", Source: testLoginDir + "/a", Target: "/run/workfort-auth/b", ReadOnly: true},
	} {
		if err := x.d.checkBinds([]mount{m}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// With one setting only, the other's folders are refused.
	_, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, func(c *Config) { c.LoginKeeperDir = testLoginDir })
	if err := d.checkBinds([]mount{{Type: "bind", Source: testKeeperDir + "/a", Target: "/run/workfort-auth/a", ReadOnly: true}}); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("auth folder without the setting: %v", err)
	}
}

func TestCreateAgentWithLoginAccount(t *testing.T) {
	x := newAccountFixture(t)
	spec := testAgentSpec()
	spec.Secrets, spec.Account = nil, &domain.WorkerAccount{CandidateID: "a:m", CredentialRef: "a", Harness: "claude-agent-acp"}
	x.loginSignIn("a", "claude-agent-acp", time.Now())
	res, err := x.d.CreateAgentWithAccount(t.Context(), testAgentSpec(), func(context.Context) ([]domain.AgentContainerSpec, error) {
		return []domain.AgentContainerSpec{spec}, nil
	})
	if err != nil || res.Status != domain.WakeStatusWaking {
		t.Fatalf("res %+v, %v", res, err)
	}
	if got := mountsOf(x.f.containers["workfort-agent-onboarding"]); !slices.Contains(got, testLoginDir+"/a:/run/workfort-auth/a:ro") {
		t.Errorf("mounts = %v", got)
	}
	if got := x.hive.runtimes[len(x.hive.runtimes)-1]; got != runtimeACP {
		t.Errorf("runtimes %v", x.hive.runtimes)
	}
}
