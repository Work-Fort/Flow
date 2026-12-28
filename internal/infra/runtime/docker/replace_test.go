// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const testAgentContainer = "workfort-agent-onboarding"

func TestReplaceStaleAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		change  func(*fakeEngine, *domain.AgentContainerSpec)
		replace bool
	}{
		"nothing":        {func(*fakeEngine, *domain.AgentContainerSpec) {}, false},
		"secret content": {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.Secrets[0].Data = "other" }, false},
		"image ID":       {func(f *fakeEngine, _ *domain.AgentContainerSpec) { f.imageID = "sha256:new" }, true},
		"env":            {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.Env["ROLE"] = "dev" }, true},
		"runtime":        {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.Env[envRuntime] = "adjutant-acp" }, true},
		"size":           {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.Cores = 3 }, true},
		"share":          {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.Shares = []string{"team"} }, true},
		"restart policy": {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.RestartPolicy = "no" }, true},
		"provider":       {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.AgentProviderID = "ap_2" }, true},
		"provider key":   {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.AgentProviderGeneration++ }, true},
		"network":        {func(_ *fakeEngine, s *domain.AgentContainerSpec) { s.NetworkSettings = "proxy" }, true},
		"subscription": {func(_ *fakeEngine, s *domain.AgentContainerSpec) {
			s.Secrets, s.SignIn = nil, &domain.WorkerSignIn{Volume: "workfort-signin-ap_1", Mount: "/home/agent/.claude"}
		}, true},
		"no fingerprint": {func(f *fakeEngine, _ *domain.AgentContainerSpec) {
			delete(f.containers[testAgentContainer].body.Labels, labelFingerprint)
		}, true},
		"not made by Flow": {func(f *fakeEngine, _ *domain.AgentContainerSpec) {
			f.containers[testAgentContainer].body.Labels = map[string]string{}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			m := newFakeMinter("flow")
			d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
			f.imageID = "sha256:old"
			spec := testAgentSpec()
			spec.AgentProvider, spec.AgentProviderID, spec.AgentProviderGeneration = "work", "ap_1", 1
			start := func(status domain.WakeStatus) *fakeContainer {
				t.Helper()
				if res, err := d.CreateAgent(t.Context(), spec); err != nil || res.Status != status || res.NexusVMID != f.containers[testAgentContainer].id {
					t.Fatalf("%+v, %v", res, err)
				}
				return f.containers[testAgentContainer]
			}
			first := start(domain.WakeStatusWaking)
			f.set(func() { f.putFile(testRunnerData, "sessions.db") })
			volumes := maps.Clone(f.volumes)
			tc.change(f, &spec)

			// A running container is never touched.
			if c := start(domain.WakeStatusAlreadyRunning); c != first || m.minted != 1 {
				t.Fatal("a running agent was replaced")
			}
			if _, err := d.StopAgent(t.Context(), "onboarding"); err != nil {
				t.Fatal(err)
			}
			c := start(domain.WakeStatusWaking)
			if (c != first) != tc.replace || c.status != "running" || m.live["onboarding"] != 1 {
				t.Errorf("replaced = %v, want %v (status %s, keys %v)", c != first, tc.replace, c.status, m.live)
			}
			for v := range volumes {
				if f.volumes[v] == nil {
					t.Errorf("volume %s is gone", v)
				}
			}
			if !f.files[testRunnerData]["sessions.db"] || len(f.containers) != 1 {
				t.Errorf("files %v, containers %v", f.files, f.containers)
			}
			// From now on it is up to date.
			if _, err := d.StopAgent(t.Context(), "onboarding"); err != nil {
				t.Fatal(err)
			}
			if start(domain.WakeStatusWaking) != c {
				t.Error("replaced once more without a change")
			}
		})
	}
}

// What can be checked is checked while the old container is still there. If the
// new one fails all the same, the next start makes it.
func TestReplaceStaleAgentFails(t *testing.T) {
	f, sock := newFakeEngine(t)
	m := newFakeMinter("flow")
	d := newTestDriver(t, sock, func(c *Config) { c.Minters = []KeyMinter{m} })
	spec := testAgentSpec()
	if _, err := d.CreateAgent(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if _, err := d.StopAgent(t.Context(), "onboarding"); err != nil {
		t.Fatal(err)
	}
	first := f.containers[testAgentContainer]
	kept := func(what string, spec domain.AgentContainerSpec) {
		t.Helper()
		if _, err := d.CreateAgent(t.Context(), spec); err == nil {
			t.Errorf("%s: no error", what)
		}
		if f.containers[testAgentContainer] != first || m.live["onboarding"] != 1 || m.minted != 1 {
			t.Errorf("%s: container %v, keys %v", what, f.containers, m.live)
		}
	}
	other := spec
	other.Image = "not-here"
	kept("missing image", other)
	other = spec
	other.Shares = []string{"hive-data"}
	f.volumes["hive-data"] = map[string]string{labelLocal: "1"}
	kept("foreign volume", other)
	spec.Cores = 3
	f.fail["DELETE /containers/cid1"] = 409
	kept("container in use", spec)
	delete(f.fail, "DELETE /containers/cid1")

	f.fail["POST /containers/create"] = 500
	if _, err := d.CreateAgent(t.Context(), spec); !errors.Is(err, domain.ErrRuntimeUnavailable) ||
		!strings.Contains(err.Error(), "next start creates it again") || !strings.Contains(err.Error(), "injected failure") {
		t.Errorf("err = %v", err)
	}
	delete(f.fail, "POST /containers/create")
	if res, err := d.CreateAgent(t.Context(), spec); err != nil || res.Status != domain.WakeStatusWaking || f.containers[testAgentContainer].status != "running" {
		t.Errorf("next start: %+v, %v", res, err)
	}
}

func TestReplaceStaleAgentAccounts(t *testing.T) {
	x := newAccountFixture(t)
	account := func(ref string) domain.AgentContainerSpec {
		s := testAgentSpec()
		s.Secrets, s.Account = nil, &domain.WorkerAccount{CandidateID: ref + ":m", CredentialRef: ref}
		return s
	}
	start := func(specs ...domain.AgentContainerSpec) (*fakeContainer, error) {
		t.Helper()
		_, err := x.d.CreateAgentWithAccount(t.Context(), testAgentSpec(), func(context.Context) ([]domain.AgentContainerSpec, error) { return specs, nil })
		c := x.f.containers[testAgentContainer]
		if err == nil {
			if _, serr := x.d.StopAgent(t.Context(), "onboarding"); serr != nil {
				t.Fatal(serr)
			}
		}
		return c, err
	}
	x.signIn("b", time.Now())
	first, err := start(account("a"), account("b"))
	if err != nil || first.body.Labels[labelCandidate] != "b:m" {
		t.Fatalf("%+v, %v", first, err)
	}
	// The account before it still needs a sign-in, so nothing changes.
	if c, err := start(account("a"), account("b")); err != nil || c != first {
		t.Errorf("replaced for an account without sign-in: %v", err)
	}
	// Switched to an account that nobody signed in to: the container stays.
	var signIn *domain.AccountSignInError
	if c, err := start(account("a")); !errors.As(err, &signIn) || c != first || x.hive.live["onboarding"] != 1 {
		t.Errorf("not signed in: %v, keys %v", err, x.hive.live)
	}
	x.signIn("a", time.Now())
	second, err := start(account("a"), account("b"))
	if err != nil || second == first || second.body.Labels[labelCandidate] != "a:m" || x.hive.live["onboarding"] != 1 {
		t.Errorf("switched: %+v, %v, keys %v", second, err, x.hive.live)
	}
	// To an API key of Flow's own provider, and back.
	key := testAgentSpec()
	key.AgentProvider, key.AgentProviderID = "work", "ap_1"
	if c, err := start(key); err != nil || c == second || c.body.Labels[labelCandidate] != "" {
		t.Errorf("to a key: %v", err)
	}
	if c, err := start(account("a")); err != nil || c.body.Labels[labelCandidate] != "a:m" || len(x.f.containers) != 1 {
		t.Errorf("back: %v, containers %v", err, x.f.containers)
	}
}

// An older Flow created agents without a volume for the runner's data.
func TestReplaceStaleAgentMovesRunnerData(t *testing.T) {
	var layer bytes.Buffer
	tw := tar.NewWriter(&layer)
	for _, name := range []string{"state/sessions.db", "state/claude/projects/p.jsonl", "state/" + claudeCopy, "state/copilot/token"} {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: 1, Mode: 0o600}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte("x"))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		candidate string
		want      []string
	}{
		"own sign-in": {"", []string{claudeCopy, "claude/projects/p.jsonl", "sessions.db"}},
		"account":     {"a:m", []string{"claude/projects/p.jsonl", "sessions.db"}},
	} {
		t.Run(name, func(t *testing.T) {
			f, sock := newFakeEngine(t)
			d := newTestDriver(t, sock, nil)
			f.layer = layer.Bytes()
			labels := map[string]string{labelLocal: "1", labelAgent: "onboarding"}
			if tc.candidate != "" {
				labels[labelCandidate] = tc.candidate
			}
			f.seed(testAgentContainer, "exited", labels)
			old := f.containers[testAgentContainer]
			// A provider's sign-in volume is not the runner's data.
			old.body.HostConfig.Mounts = []mount{{Type: "volume", Source: "workfort-signin-ap_1", Target: "/state/copilot"}}

			f.fail["PUT /containers/"] = 500
			if _, err := d.CreateAgent(t.Context(), testAgentSpec()); err == nil || f.containers[testAgentContainer] != old {
				t.Fatalf("failed copy: %v, containers %v", err, f.containers)
			}
			delete(f.fail, "PUT /containers/")
			if _, err := d.CreateAgent(t.Context(), testAgentSpec()); err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(f.files[testRunnerData])); !slices.Equal(got, tc.want) {
				t.Errorf("files = %v, want %v", got, tc.want)
			}
			if c := f.containers[testAgentContainer]; c == old || len(f.containers) != 1 {
				t.Errorf("containers = %v", f.containers)
			}
		})
	}
}

func TestAgentContainerState(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	f.seed("workfort-agent-up", "running", nil)
	f.seed("workfort-agent-down", "exited", nil)
	f.seed("workfort-agent-worker", "running", map[string]string{labelWorkItem: "wi_1"})
	for id, want := range map[string]domain.AgentContainerState{
		"up": domain.AgentContainerRunning, "down": domain.AgentContainerStopped,
		"worker": domain.AgentContainerNone, "nobody": domain.AgentContainerNone, "../x": domain.AgentContainerNone,
	} {
		if got, err := d.AgentContainerState(t.Context(), id); err != nil || got != want {
			t.Errorf("%s: %s, %v", id, got, err)
		}
	}
	f.fail["GET /containers/"] = 500
	if _, err := d.AgentContainerState(t.Context(), "up"); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Errorf("engine down: %v", err)
	}
}
