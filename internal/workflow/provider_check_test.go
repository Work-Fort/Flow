// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// fakeTester stands in for the local runtime's provider tests.
type fakeTester struct {
	code   int
	err    error
	during func(ctx context.Context) // runs while the container would
	specs  []domain.WorkerSpec
	limits []time.Duration
	sweeps chan struct{}
}

func (f *fakeTester) TestProvider(ctx context.Context, spec domain.WorkerSpec, limit time.Duration) (int, error) {
	f.specs, f.limits = append(f.specs, spec), append(f.limits, limit)
	if f.during != nil {
		f.during(ctx)
	}
	return f.code, f.err
}

func (f *fakeTester) SweepProviderTests(context.Context) error {
	f.sweeps <- struct{}{}
	return nil
}

func newTesterFixture(t *testing.T) (*queueFixture, *fakeTester) {
	t.Helper()
	f, ft := newProviderFixture(t, `{}`), &fakeTester{sweeps: make(chan struct{}, 100)}
	f.svc.workers.tester = ft
	return f, ft
}

func (f *queueFixture) testProvider(t *testing.T, p *domain.AgentProvider, model string) *ProviderTest {
	t.Helper()
	res, err := f.svc.TestAgentProvider(context.Background(), p.ID, model, "human")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestProviderTest_ResultsAndStatus(t *testing.T) {
	const ready, rejected = domain.AgentProviderReady, domain.AgentProviderKeyRejected
	for _, tc := range []struct {
		code          int
		err           error
		want          domain.ProviderTestResult
		before, after domain.AgentProviderStatus
	}{
		{0, nil, "ok", rejected, ready},
		{0, nil, "ok", ready, ready},
		{77, nil, "sign_in_rejected", ready, rejected},
		{77, nil, "sign_in_rejected", rejected, rejected},
		{1, nil, "failed", ready, ready},
		{2, nil, "failed", rejected, rejected},
		{78, nil, "model_not_found", rejected, rejected},
		{79, nil, "unreachable", rejected, rejected},
		{80, nil, "limit_reached", ready, ready},
		{81, nil, "tool_missing", ready, ready},
		{82, nil, "timeout", rejected, rejected},
		{137, nil, "failed", ready, ready},
		{0, fmt.Errorf("x: %w", domain.ErrProviderTestTimeout), "timeout", rejected, rejected},
		{0, fmt.Errorf("no image: %w", domain.ErrNotFound), "failed", rejected, rejected},
	} {
		t.Run(fmt.Sprintf("%d %v %s", tc.code, tc.err, tc.before), func(t *testing.T) {
			f, ft := newTesterFixture(t)
			p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
			if _, err := f.store.SetAgentProviderStatus(context.Background(), p.ID, p.Generation, tc.before); err != nil {
				t.Fatal(err)
			}
			ft.code, ft.err = tc.code, tc.err
			res := f.testProvider(t, p, "")
			if res.Result != tc.want || res.Model != "model-work" || res.TestedAt.IsZero() || res.Duration < 0 {
				t.Errorf("= %+v, want %s", res, tc.want)
			}
			f.wantStatus(t, p, tc.after)
			if msgs := f.chat.all(); len(msgs) != 0 {
				t.Errorf("notices = %v", msgs)
			}
			events, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
			if err != nil {
				t.Fatal(err)
			}
			last := events[len(events)-1]
			var payload map[string]string
			if err := json.Unmarshal(last.Payload, &payload); err != nil || last.Type != domain.AuditEventAgentProviderTested || last.AgentID != "human" {
				t.Fatalf("last event = %+v, %v", last, err)
			}
			if want := map[string]string{"agent_provider_id": p.ID, "name": "work", "kind": "anthropic", "model": "model-work", "result": string(tc.want), "actor": "human"}; !maps.Equal(payload, want) {
				t.Errorf("audit payload = %v", payload)
			}
		})
	}
}

func TestProviderTest_Spec(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	log.SetLevel(log.DebugLevel)
	t.Cleanup(func() { log.SetOutput(os.Stderr); log.SetLevel(log.InfoLevel) })
	f, ft := newTesterFixture(t)
	f.svc.workers.defaults.NetworkID = "net"
	f.svc.workers.defaults.Cores = 3
	p := f.addProvider(t, domain.AgentProviderOpenAICompatible, "mac")
	if _, err := f.svc.SetAgentNetwork(context.Background(), domain.AgentNetwork{HTTPSProxy: "http://u:pw@proxy:1", NoProxy: "intra"}, "human"); err != nil {
		t.Fatal(err)
	}
	if res := f.testProvider(t, p, "other"); res.Model != "other" {
		t.Errorf("model = %s", res.Model)
	}
	s := ft.specs[0]
	if want := map[string]string{
		"ADJUTANT_PROVIDER": "openai-compatible", "ADJUTANT_NATIVE_MODEL": "other", "ADJUTANT_LOCAL_MODE": "true",
		"ADJUTANT_NATIVE_BASE_URL": "http://localhost:1/mac", "ADJUTANT_NATIVE_API_KEY_FILE": providerKeyPath, "ADJUTANT_PROXY_FILE": proxyFilePath,
	}; !maps.Equal(s.Env, want) {
		t.Errorf("env = %v", s.Env)
	}
	if s.Image != "openai" || s.NetworkID != "net" || s.Cores != 3 || !s.HostGateway || s.WorkItemID != "" || s.AgentProvider != "mac" || s.SignIn != nil || ft.limits[0] != 65*time.Second {
		t.Errorf("spec = %+v, limit %s", s, ft.limits[0])
	}
	files := map[string]string{}
	for _, sec := range s.Secrets {
		files[sec.Path] = sec.Data.Reveal()
	}
	if len(files) != 2 || files[providerKeyPath] != "key-mac" || !strings.HasPrefix(files[proxyFilePath], "HTTPS_PROXY=http://u:pw@proxy:1\nNO_PROXY=intra,") {
		t.Errorf("%d files", len(files))
	}
	if cur, err := f.svc.GetAgentProvider(context.Background(), p.ID); err != nil || cur.Model != "model-mac" {
		t.Errorf("the provider's model changed: %v, %v", cur, err)
	}

	if _, err := f.svc.TestAgentProvider(context.Background(), p.ID, "a\nb", "human"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("bad model: %v", err)
	}
	if _, err := f.svc.TestAgentProvider(context.Background(), "prv_x", "", "human"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown provider: %v", err)
	}
	if len(ft.specs) != 1 {
		t.Errorf("%d tests ran, want 1", len(ft.specs))
	}
	events, err := f.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{})
	if err != nil {
		t.Fatal(err)
	}
	audit, _ := json.Marshal(events)
	for _, secret := range []string{"key-mac", "localhost:1", "pw@"} {
		if strings.Contains(logs.String()+string(audit), secret) {
			t.Errorf("the log or an audit event reveals %q", secret)
		}
	}
}

// TestProviderTest_ChangedMeanwhile checks that a result only counts for the
// settings it was obtained with.
func TestProviderTest_ChangedMeanwhile(t *testing.T) {
	name, model, secret := "renamed", "m2", domain.Secret("key-new")
	for what, tc := range map[string]struct {
		patch domain.AgentProviderPatch
		want  domain.AgentProviderStatus
	}{
		"new key":            {domain.AgentProviderPatch{Secret: &secret}, domain.AgentProviderReady},
		"new name and model": {domain.AgentProviderPatch{Name: &name, Model: &model}, domain.AgentProviderKeyRejected},
	} {
		t.Run(what, func(t *testing.T) {
			f, ft := newTesterFixture(t)
			p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
			ft.code, ft.during = 77, func(context.Context) { f.update(t, p, tc.patch) }
			if res := f.testProvider(t, p, ""); res.Result != domain.ProviderTestSignInRejected {
				t.Errorf("result = %s", res.Result)
			}
			f.wantStatus(t, p, tc.want)
		})
	}
	t.Run("ok for an old key", func(t *testing.T) {
		f, ft := newTesterFixture(t)
		p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
		ft.during = func(context.Context) {
			f.newKey(t, p, "key-new")
			if _, err := f.store.SetAgentProviderStatus(context.Background(), p.ID, p.Generation+1, domain.AgentProviderKeyRejected); err != nil {
				t.Error(err)
			}
		}
		f.testProvider(t, p, "")
		f.wantStatus(t, p, domain.AgentProviderKeyRejected)
	})
	t.Run("deleted", func(t *testing.T) {
		f, ft := newTesterFixture(t)
		p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
		ft.during = func(context.Context) {
			if err := f.svc.RemoveAgentProvider(context.Background(), p.ID, "human"); err != nil {
				t.Error(err)
			}
		}
		if res := f.testProvider(t, p, ""); res.Result != domain.ProviderTestOK {
			t.Errorf("result = %s", res.Result)
		}
	})
}

func TestProviderTest_StartsWaitingWork(t *testing.T) {
	f, ft := newTesterFixture(t)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	ft.code = 77
	f.testProvider(t, p, "")
	f.startWith(t, "wi_a", "", `{}`)
	if s := f.info(t, "wi_a").State; s != WorkerStateWaitingProvider {
		t.Fatalf("state = %s", s)
	}
	for _, code := range []int{1, 80} {
		ft.code = code
		f.testProvider(t, p, "")
	}
	wantIDs(t, "started", f.ll.attempts)
	ft.code = 0
	f.testProvider(t, p, "")
	wantIDs(t, "started", f.ll.started, "wi_a")
}

func TestProviderTest_OneAtATime(t *testing.T) {
	f, ft := newTesterFixture(t)
	p, other := f.addProvider(t, domain.AgentProviderAnthropic, "work"), f.addProvider(t, domain.AgentProviderAnthropic, "other")
	ft.during = func(context.Context) {
		ft.during = nil
		if _, err := f.svc.TestAgentProvider(context.Background(), p.ID, "", "human"); !errors.Is(err, domain.ErrInvalidState) {
			t.Errorf("parallel test of the same provider: %v", err)
		}
		f.testProvider(t, other, "")
	}
	f.testProvider(t, p, "")
	f.testProvider(t, p, "")
	if len(ft.specs) != 3 {
		t.Errorf("%d tests ran, want 3", len(ft.specs))
	}
}

func TestProviderTest_BudgetAndDisconnect(t *testing.T) {
	f, ft := newTesterFixture(t)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	if l := defaultProviderTestLimits; l.run+l.record+5*time.Second > ProviderTestBudget || l.check >= l.run || l.check <= time.Minute {
		t.Errorf("limits %+v do not fit", l)
	}
	f.svc.workers.testLimits.run = 50 * time.Millisecond
	ft.err = domain.ErrProviderTestTimeout
	ft.during = func(ctx context.Context) { <-ctx.Done() }
	if res := f.testProvider(t, p, ""); res.Result != domain.ProviderTestTimeout || res.Duration > 5*time.Second {
		t.Errorf("= %+v", res)
	}

	f.svc.workers.testLimits.run = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	ft.err = context.Canceled
	ft.during = func(ctx context.Context) { cancel(); <-ctx.Done() }
	if res, err := f.svc.TestAgentProvider(ctx, p.ID, "", "human"); !errors.Is(err, context.Canceled) {
		t.Errorf("client gone: %+v, %v", res, err)
	}
	f.wantStatus(t, p, domain.AgentProviderReady)
	ft.during, ft.err = nil, nil
	f.testProvider(t, p, "") // no longer counts as running
}

func TestProviderTest_Unavailable(t *testing.T) {
	f, _ := newTesterFixture(t)
	p := f.addProvider(t, domain.AgentProviderAnthropic, "work")
	f.svc.workers.tester = nil
	if _, err := f.svc.TestAgentProvider(context.Background(), p.ID, "", "human"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("a runtime without tests: %v", err)
	}
	f.svc.workers.defaults.AgentProviders = nil
	if _, err := f.svc.TestAgentProvider(context.Background(), p.ID, "", "human"); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("not local: %v", err)
	}
}

func TestProviderTest_ReconcilerSweeps(t *testing.T) {
	f, ft := newTesterFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.svc.RunWorkerReconciler(ctx, 10*time.Millisecond) }()
	for range 3 { // at the start and then regularly
		select {
		case <-ft.sweeps:
		case <-time.After(5 * time.Second):
			t.Fatal("no sweep")
		}
	}
	cancel()
	<-done
	f.svc.WaitWorkers()
}
