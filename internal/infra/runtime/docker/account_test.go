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

const testKeeperDir = "/home/kaz/.local/state/workfort/auth-keeper"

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
		c.Minters, c.AuthKeeperDir = []KeyMinter{x.flow, x.hive}, testKeeperDir
	})
	return x
}

func (x *accountFixture) signIn(ref string, at time.Time) {
	x.f.set(func() { x.f.host[testKeeperDir+"/"+ref] = &fileStat{Size: 10, Mtime: at} })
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
