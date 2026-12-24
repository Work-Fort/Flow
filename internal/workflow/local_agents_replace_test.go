// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// A stopped agent goes to the runtime with what it should run now; the runtime
// decides whether its container is outdated.
func TestStartAgent_StoppedWithSpec(t *testing.T) {
	svc, rt := newAgentService(t)
	rt.running["a1"] = false
	spec := &domain.AgentWakeSpec{Cores: 3}

	// The provider it should use cannot be used: it does not start on the old one.
	if res, err := svc.StartAgent(t.Context(), "a1", spec); err != nil || res.Status != domain.WakeStatusNotWakeable || rt.running["a1"] {
		t.Fatalf("no provider: %+v, %v", res, err)
	}
	p := addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	if res, err := svc.StartAgent(t.Context(), "a1", spec); err != nil || res.Status != domain.WakeStatusWaking || len(rt.created) != 1 {
		t.Fatalf("%+v, %v, created %v", res, err, rt.created)
	}
	if cs := rt.created[0]; cs.Cores != 3 || cs.AgentProviderID != p.ID || cs.AgentProviderGeneration != p.Generation {
		t.Errorf("spec = %+v", cs)
	}
	// Running, it is left alone.
	if res, err := svc.StartAgent(t.Context(), "a1", spec); err != nil || res.Status != domain.WakeStatusAlreadyRunning || len(rt.created) != 1 {
		t.Errorf("running: %+v, %v", res, err)
	}
}

func TestLocalAgentWaker_Stopped(t *testing.T) {
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	specs := &fakeSpecs{spec: &domain.AgentWakeSpec{Cores: 1}}
	w := svc.LocalAgentWaker(specs)
	for name, tc := range map[string]struct {
		spec    *domain.AgentWakeSpec
		err     error
		created int
	}{
		"spec":      {specs.spec, nil, 1},
		"no spec":   {nil, nil, 0},
		"Hive down": {nil, fmt.Errorf("hive: %w", domain.ErrRuntimeUnavailable), 0},
	} {
		rt.running["a1"], rt.created = false, nil
		specs.spec, specs.err = tc.spec, tc.err
		res, err := w.WakeAgent(t.Context(), domain.WakeAgentRequest{AgentID: "a1"})
		if err != nil || res.Status != domain.WakeStatusWaking || len(rt.created) != tc.created {
			t.Errorf("%s: %+v, %v, created %d", name, res, err, len(rt.created))
		}
	}
}

// failingResolver is a Hive that cannot be asked while err is set.
type failingResolver struct {
	domain.CandidateResolver
	err error
}

func (r *failingResolver) ResolveCandidates(ctx context.Context, req domain.CandidateRequest) (*domain.CandidateSet, error) {
	if r.err != nil {
		return nil, r.err
	}
	return r.CandidateResolver.ResolveCandidates(ctx, req)
}

// While Hive cannot be asked for accounts, a stopped agent starts as it was and
// does not move to Flow's own provider. A new one does.
func TestStartAgent_StoppedWithoutHive(t *testing.T) {
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	agents := accountAgents{rt, &accountTokens{tokens: map[string]time.Time{"a": time.Now()}, keys: map[string]bool{}}}
	hive := &failingResolver{CandidateResolver: &fakeResolver{set: candidateSet(chatGPT("a"))}, err: errors.New("hive is down")}
	defaults := svc.workers.defaults
	defaults.Routing = &RoutingDefaults{Resolver: hive}
	svc.WithWorkers(agents, defaults)
	rt.running["old"] = false
	start := func(id string) {
		t.Helper()
		if res, err := svc.StartAgent(t.Context(), id, &domain.AgentWakeSpec{}); err != nil || res.Status != domain.WakeStatusWaking {
			t.Fatalf("%s: %+v, %v", id, res, err)
		}
	}
	start("old")
	if len(rt.created) != 0 {
		t.Errorf("replaced by %+v", rt.created)
	}
	start("new")
	if len(rt.created) != 1 || rt.created[0].AgentProvider != "work" {
		t.Errorf("created %+v", rt.created)
	}
	rt.running["old"], hive.err = false, nil
	start("old")
	if len(rt.created) != 2 || rt.created[1].Account == nil {
		t.Errorf("created %+v", rt.created)
	}
	// Hive answers that it has no account: Flow's own provider it is.
	rt.running["old"], hive.err = false, fmt.Errorf("no profile: %w", domain.ErrNotFound)
	start("old")
	if len(rt.created) != 3 || rt.created[2].AgentProvider != "work" {
		t.Errorf("created %+v", rt.created)
	}
}

// noQuota is an Allot that allows no candidate.
func noQuota(domain.QuotaSelectRequest) (string, error) {
	return `{"allow":false,"reason":"all used up","ranked":[]}`, nil
}

// An agent starts without quota too, on the account that Hive names first.
// Nothing would wake it again when the quota resets.
func TestStartAgent_NoQuota(t *testing.T) {
	for name, tc := range map[string]struct {
		now  []string // Hive's candidates at the second start
		want string
		same bool // the runtime gets what the container was created from, so it keeps it
	}{
		"unchanged account": {[]string{chatGPT("a")}, "a", true},
		"switched account":  {[]string{chatGPT("b")}, "b", false},
		"several accounts":  {[]string{chatGPT("b"), chatGPT("a")}, "b", false},
		"first signed out":  {[]string{chatGPT("out"), chatGPT("a")}, "a", true},
	} {
		t.Run(name, func(t *testing.T) {
			svc, rt := newAgentService(t)
			agents := accountAgents{rt, &accountTokens{tokens: map[string]time.Time{"a": time.Now(), "b": time.Now()}, keys: map[string]bool{}}}
			hive, allot := &fakeResolver{set: candidateSet(chatGPT("a"))}, &fakeSelector{answer: selectFirstOffered}
			defaults := svc.workers.defaults
			defaults.Routing = &RoutingDefaults{Resolver: hive, Selector: allot}
			svc.WithWorkers(agents, defaults)
			start := func() domain.AgentContainerSpec {
				t.Helper()
				if res, err := svc.StartAgent(t.Context(), "a1", &domain.AgentWakeSpec{}); err != nil || res.Status != domain.WakeStatusWaking || !rt.running["a1"] {
					t.Fatalf("%+v, %v", res, err)
				}
				return rt.created[len(rt.created)-1]
			}
			first := start()
			if _, err := svc.StopAgent(t.Context(), "a1"); err != nil {
				t.Fatal(err)
			}
			hive.set, allot.answer = candidateSet(tc.now...), noQuota
			second := start()
			if len(allot.bodies) != 2 {
				t.Errorf("Allot was asked %d times", len(allot.bodies))
			}
			if second.Account == nil || second.Account.CredentialRef != tc.want {
				t.Errorf("account %+v, want %s", second.Account, tc.want)
			}
			if same := reflect.DeepEqual(first, second); same != tc.same {
				t.Errorf("same container = %v, want %v:\n%+v\n%+v", same, tc.same, first, second)
			}
		})
	}
}

// Changed network settings make a container outdated; the runtime learns that
// without the proxy's password.
func TestStartAgent_NetworkSettings(t *testing.T) {
	svc, rt := newAgentService(t)
	addTestProvider(t, svc, domain.AgentProviderAnthropic, "work")
	settings := func(n domain.AgentNetwork) string {
		t.Helper()
		if _, err := svc.store.PutAgentNetwork(t.Context(), n); err != nil {
			t.Fatal(err)
		}
		rt.running["a1"] = false
		if _, err := svc.StartAgent(t.Context(), "a1", &domain.AgentWakeSpec{}); err != nil {
			t.Fatal(err)
		}
		return rt.created[len(rt.created)-1].NetworkSettings
	}
	seen := map[string]bool{}
	for _, n := range []domain.AgentNetwork{
		{}, {HTTPProxy: "http://proxy:1"}, {HTTPSProxy: "http://proxy:1"}, {HTTPProxy: "http://proxy:2"},
		{HTTPProxy: "http://jane:s3cret@proxy:1"}, {HTTPProxy: "http://proxy:1", NoProxy: "intranet"}, {CABundle: "pem"},
	} {
		got := settings(n)
		if seen[got] || strings.Contains(got, "s3cret") || strings.Contains(got, "jane") {
			t.Errorf("%d: settings %q", len(seen), got)
		}
		seen[got] = true
	}
}
