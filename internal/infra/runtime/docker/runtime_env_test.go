// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// runtimeVars returns the runtime settings of a container's environment.
func runtimeVars(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool { return !strings.HasPrefix(kv, envRuntime+"=") })
}

// Adjutant's unified image starts adjutant-native unless it is told otherwise,
// so every container that runs it must name its runtime.
func TestContainersNameTheirRuntime(t *testing.T) {
	const acp, native = "adjutant-acp", "adjutant-native"
	signIn := &domain.WorkerSignIn{Volume: testSignInVolume, Mount: "/state/claude"}
	for name, tc := range map[string]struct {
		provider string
		signIn   *domain.WorkerSignIn
		account  *domain.WorkerAccount
		override string
		want     string
	}{
		"no provider":        {want: acp},
		"API key":            {provider: "work", want: native},
		"sign-in":            {provider: "claude", signIn: signIn, want: acp},
		"native account":     {account: &domain.WorkerAccount{CredentialRef: "a1"}, want: native},
		"login account":      {account: &domain.WorkerAccount{CredentialRef: "l1", Harness: "claude-agent-acp"}, want: acp},
		"override to native": {override: native, want: native},
		"override to ACP":    {provider: "work", override: acp, want: acp},
	} {
		t.Run(name, func(t *testing.T) {
			x := newAccountFixture(t)
			env := map[string]string{"FLOW_URL": "http://flow:17200"}
			if tc.override != "" {
				env[envRuntime] = tc.override
			}
			before := maps.Clone(env)
			check := func(what string, got []string) {
				t.Helper()
				if want := []string{envRuntime + "=" + tc.want}; !slices.Equal(runtimeVars(got), want) {
					t.Errorf("%s: env = %v, want %v", what, got, want)
				}
			}

			worker := testSpec()
			worker.Env, worker.AgentProvider, worker.SignIn, worker.Account = env, tc.provider, tc.signIn, tc.account
			check("worker", x.d.containerBody(worker, testImage, testVolume, map[string]string{}, nil).Env)

			agent := testAgentSpec()
			agent.Env, agent.AgentProvider, agent.SignIn, agent.Account = env, tc.provider, tc.signIn, tc.account
			check("agent", x.d.agentBody(agent).Env)

			if tc.provider != "" { // only providers are tested
				x.f.set(func() { x.f.fail["DELETE /containers/"] = 500 }) // keep it to look at it
				x.f.wait = `{"StatusCode":0}`
				spec := domain.WorkerSpec{Image: testImage, Env: env, AgentProvider: tc.provider, SignIn: tc.signIn}
				if code, err := x.d.TestProvider(t.Context(), spec, time.Minute); code != 0 || err != nil {
					t.Fatalf("provider test = %d, %v", code, err)
				}
				tests := x.f.testContainers()
				if len(tests) != 1 {
					t.Fatalf("test containers = %v", tests)
				}
				x.f.mu.Lock()
				check("provider test", x.f.containers[tests[0]].body.Env)
				x.f.mu.Unlock()
			}
			if !maps.Equal(env, before) {
				t.Errorf("the spec's environment was changed to %v", env)
			}
		})
	}
}

// A change of runtime alone, whether resolved or set, needs a new container.
func TestFingerprintIncludesTheRuntime(t *testing.T) {
	x := newAccountFixture(t)
	fingerprint := func(change func(*domain.AgentContainerSpec)) string {
		t.Helper()
		spec := testAgentSpec()
		change(&spec)
		sum, err := x.d.agentFingerprint(spec, "sha256:image")
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	acp := fingerprint(func(*domain.AgentContainerSpec) {})
	native := fingerprint(func(s *domain.AgentContainerSpec) { s.AgentProvider = "work" })
	if acp == native {
		t.Error("the runtime does not change the fingerprint")
	}
	if got := fingerprint(func(s *domain.AgentContainerSpec) { s.Env[envRuntime] = "adjutant-native" }); got != native {
		t.Error("the same runtime, set explicitly, has another fingerprint")
	}
}

func TestAccountCheckNamesItsRuntime(t *testing.T) {
	for harness, want := range map[string]string{"": "adjutant-native", "claude-agent-acp": "adjutant-acp"} {
		x := newAccountFixture(t)
		x.signIn("a1", time.Now())
		x.loginSignIn("l1", "claude-agent-acp", time.Now())
		x.f.set(func() { x.f.fail["DELETE /containers/"] = 500 }) // keep it to look at it
		ref := "a1"
		if harness != "" {
			ref = "l1"
		}
		if ok, err := x.d.AccountSignedIn(t.Context(), testImage, domain.WorkerAccount{CredentialRef: ref, Harness: harness}); !ok || err != nil {
			t.Fatalf("harness %q: %v, %v", harness, ok, err)
		}
		x.f.mu.Lock()
		for name, c := range x.f.containers {
			if got := runtimeVars(c.body.Env); !slices.Equal(got, []string{envRuntime + "=" + want}) {
				t.Errorf("%s: env = %v, want %s", name, got, want)
			}
		}
		if len(x.f.containers) != 1 {
			t.Errorf("containers = %d", len(x.f.containers))
		}
		x.f.mu.Unlock()
	}
}
