// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// login is a Claude or Antigravity account: adjutant-acp with the harness of
// the kind.
func login(ref, harness string) string {
	return fmt.Sprintf(`{"id":"%[1]s:m","tier":"subscription","credential_source":"auth_share","allot":{"provider":"x","account":"%[1]s","group":"g"},"profile":{"account":"%[1]s","runtime":"adjutant-acp","harness":"%[2]s","provider":"x","model":"m","credential_ref":"%[1]s"}}`, ref, harness)
}

func TestAccountKindOf(t *testing.T) {
	for _, tc := range []struct {
		runtime, harness, file string
		login, ok              bool
	}{
		{"native", "", "access-token", false, true},
		{"adjutant-native", "whatever", "access-token", false, true},
		{"adjutant-acp", "agy", "antigravity-oauth-token", true, true},
		{"adjutant-acp", "claude-agent-acp", ".credentials.json", true, true},
		{"adjutant-acp", "copilot", "github-token", true, true},
		{"adjutant-acp", "codex-acp", "", false, false},
		{"adjutant-acp", "", "", false, false},
		{"claude-acp", "claude-agent-acp", "", false, false},
	} {
		k, ok := domain.AccountKindOf(domain.CandidateProfile{Runtime: tc.runtime, Harness: tc.harness})
		if ok != tc.ok || (ok && (k.File != tc.file || k.Login != tc.login)) {
			t.Errorf("%s/%s = %+v, %v", tc.runtime, tc.harness, k, ok)
		}
	}
}

func TestUndeliverable_LoginKinds(t *testing.T) {
	f := newAccountFixture(t, `{}`)
	al := f.accountTokens
	c := domain.RoutingCandidate{CredentialSource: domain.CredentialSourceAuthShare,
		Profile: domain.CandidateProfile{Runtime: "adjutant-acp", Harness: "agy", CredentialRef: "a"}}
	if r := undeliverable(accountRuntime{nil, al}, c); r != "" {
		t.Errorf("refused: %s", r)
	}
	al.noLogin = true
	if r := undeliverable(accountRuntime{nil, al}, c); !strings.Contains(r, "--local-login-keeper-dir") {
		t.Errorf("reason = %q", r)
	}
	al.noLogin, al.noAuth = false, true // the other setting makes no difference
	if r := undeliverable(accountRuntime{nil, al}, c); r != "" {
		t.Errorf("refused: %s", r)
	}
	c.Profile = domain.CandidateProfile{Runtime: "native", CredentialRef: "a"}
	if r := undeliverable(accountRuntime{nil, al}, c); !strings.Contains(r, "--local-auth-keeper-dir") {
		t.Errorf("reason = %q", r)
	}
	c.Profile = domain.CandidateProfile{Runtime: "adjutant-acp", Harness: "codex-acp", CredentialRef: "a"}
	if r := undeliverable(nil, c); r == "" {
		t.Error("accepted an unknown harness")
	}
}

func TestHiveLoginAccounts_Worker(t *testing.T) {
	for harness, ref := range map[string]string{"agy": "agy-1", "claude-agent-acp": "claude-1", "copilot": "copilot-1"} {
		t.Run(harness, func(t *testing.T) {
			f := newAccountFixture(t, `{"env":{"ADJUTANT_CLAUDE_CREDENTIALS_FILE":"/x","ADJUTANT_GEMINI_TOKEN_FILE":"/y","COPILOT_GITHUB_TOKEN":"z","ADJUTANT_ACP_MODE":"claude","KEEP":"1"}}`, login(ref, harness))
			f.tokens[ref] = f.clock
			f.startWith(t, "wi_a", "", `{}`)
			s := f.wantRunning(t, "wi_a", ref)
			if s.Account.Harness != harness || s.Image != "acp" || s.SignIn != nil || s.AgentProvider != "" || !s.HostGateway {
				t.Errorf("spec = %+v, account %+v", s, s.Account)
			}
			for _, k := range domain.SignInStrippedEnv {
				if _, ok := s.Env[k]; ok {
					t.Errorf("%s was not removed", k)
				}
			}
			if _, ok := s.Env[envACPMode]; ok || s.Env["ADJUTANT_LOCAL_MODE"] != "true" || s.Env["KEEP"] != "1" ||
				!strings.Contains(s.Env[envDispatchProfile], `"harness":"`+harness+`"`) {
				t.Errorf("env = %v", s.Env)
			}
		})
	}
	t.Run("instance image wins", func(t *testing.T) {
		f := newAccountFixture(t, `{"image":"mine"}`, login("a", "agy"))
		f.tokens["a"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		if s := f.wantRunning(t, "wi_a", "a"); s.Image != "mine" {
			t.Errorf("image = %s", s.Image)
		}
	})
	t.Run("no worker image", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, login("a", "agy"))
		f.svc.workers.defaults.Image = ""
		f.tokens["a"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		if st := f.info(t, "wi_a").State; st == domain.WorkerStateRunning {
			t.Error("started without an image")
		}
	})
}

func TestHiveLoginAccounts_NotSignedInThenRenewed(t *testing.T) {
	f := newAccountFixture(t, `{}`, login("a", "claude-agent-acp"))
	f.addProvider(t, domain.AgentProviderAnthropic, "own")
	f.startWith(t, "wi_a", "", `{}`)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn {
		t.Fatalf("state = %s", st)
	}
	f.svc.workers.defaults.Routing.Resolver = f.hive
	f.tokens["a"] = f.clock.Add(-time.Hour)
	f.pass(time.Minute)
	s := f.wantRunning(t, "wi_a", "a")
	f.die("wi_a", domain.WorkerExitSignInRejected)
	started := len(f.ll.started)
	f.pass(time.Minute)
	if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn || len(f.ll.started) != started {
		t.Fatalf("state %s after a rejection; spec %+v", st, s.Account)
	}
	f.tokens["a"] = f.clock // renewed by the keeper
	f.pass(time.Minute)
	f.wantRunning(t, "wi_a", "a")
}

// An ordinary failure is not a rejected sign-in, for any kind.
func TestHiveLoginAccounts_OtherExitIsNotARejection(t *testing.T) {
	f := newAccountFixture(t, `{}`, login("a", "agy"), login("b", "claude-agent-acp"))
	f.tokens["a"], f.tokens["b"] = f.clock, f.clock
	f.startWith(t, "wi_a", "", `{}`)
	f.wantRunning(t, "wi_a", "a")
	f.die("wi_a", 1)
	if st := f.info(t, "wi_a").State; st == WorkerStateWaitingSignIn {
		t.Fatalf("state = %s", st)
	}
}

func TestHiveLoginAccounts_MixedKinds(t *testing.T) {
	for name, order := range map[string][]string{
		"ChatGPT first": {chatGPT("gpt"), login("cl", "claude-agent-acp")},
		"Claude first":  {login("cl", "claude-agent-acp"), chatGPT("gpt")},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAccountFixture(t, `{}`, order...)
			f.startWith(t, "wi_a", "", `{}`)
			f.svc.workers.defaults.Routing.Resolver = f.hive
			if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn {
				t.Fatalf("state = %s", st)
			}
			f.tokens["cl"] = f.clock // only the login account is signed in
			f.pass(time.Minute)
			if s := f.wantRunning(t, "wi_a", "cl"); s.Image != "acp" || s.Account.Harness != "claude-agent-acp" {
				t.Errorf("spec = %+v", s)
			}
			f.die("wi_a", domain.WorkerExitSignInRejected)
			f.tokens["gpt"] = f.clock
			f.pass(time.Minute)
			if s := f.wantRunning(t, "wi_a", "gpt"); s.Image != "openai" || s.Account.Harness != "" {
				t.Errorf("spec = %+v", s)
			}
		})
	}
}

func TestHiveLoginAccounts_MissingSetting(t *testing.T) {
	t.Run("no login keeper", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, login("cl", "claude-agent-acp"), chatGPT("gpt"))
		f.noLogin = true
		f.tokens["cl"], f.tokens["gpt"] = f.clock, f.clock
		f.startWith(t, "wi_a", "", `{}`)
		f.wantRunning(t, "wi_a", "gpt")
	})
	t.Run("no auth keeper", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, chatGPT("gpt"), login("cl", "agy"))
		f.noAuth = true
		f.tokens["cl"], f.tokens["gpt"] = f.clock, f.clock
		f.startWith(t, "wi_a", "", `{}`)
		f.wantRunning(t, "wi_a", "cl")
	})
	t.Run("unknown harness", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, login("x", "codex-acp"))
		f.addProvider(t, domain.AgentProviderAnthropic, "own")
		f.tokens["x"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		f.wantRunning(t, "wi_a", "")
	})
}

// A missing image only holds up the accounts that need it.
func TestHiveLoginAccounts_MissingImage(t *testing.T) {
	t.Run("no acp image", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, login("cl", "claude-agent-acp"), chatGPT("gpt"))
		f.svc.workers.defaults.Image = ""
		f.tokens["cl"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn {
			t.Fatalf("state = %s", st)
		}
		f.svc.workers.defaults.Routing.Resolver = f.hive
		f.pass(time.Minute) // the account without an image doesn't end the wait
		if st := f.info(t, "wi_a").State; st != WorkerStateWaitingSignIn {
			t.Fatalf("state = %s", st)
		}
		f.tokens["gpt"] = f.clock
		f.pass(time.Minute)
		f.wantRunning(t, "wi_a", "gpt")
	})
	t.Run("no native image", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, chatGPT("gpt"), login("cl", "agy"))
		f.svc.workers.defaults.AgentProviders.APIImage = ""
		f.tokens["cl"], f.tokens["gpt"] = f.clock, f.clock
		f.startWith(t, "wi_a", "", `{}`)
		f.wantRunning(t, "wi_a", "cl")
	})
	t.Run("none", func(t *testing.T) {
		f := newAccountFixture(t, `{}`, login("cl", "agy"))
		f.svc.workers.defaults.Image = ""
		f.tokens["cl"] = f.clock
		f.startWith(t, "wi_a", "", `{}`)
		if i := f.info(t, "wi_a"); i.State == domain.WorkerStateRunning || !strings.Contains(i.LastSpawnError, "set --local-worker-image") {
			t.Errorf("info = %+v", i)
		}
	})
	t.Run("persistent agent", func(t *testing.T) {
		svc, rt := newAgentService(t)
		agents := accountAgents{rt, &accountTokens{tokens: map[string]time.Time{"cl": time.Now(), "gpt": time.Now()}, keys: map[string]bool{}}}
		defaults := svc.workers.defaults
		defaults.Image = ""
		defaults.AgentProviders.APIImage = "native"
		defaults.Routing = &RoutingDefaults{Resolver: keyedResolver{&fakeResolver{set: candidateSet(login("cl", "claude-agent-acp"), chatGPT("gpt"))}, agents.keys}}
		svc.WithWorkers(agents, defaults)
		svc.workers.sync = true
		if _, err := svc.StartAgent(t.Context(), "a1", &domain.AgentWakeSpec{}); err != nil || len(rt.created) != 1 || rt.created[0].Account.CredentialRef != "gpt" {
			t.Fatalf("created %+v, %v", rt.created, err)
		}
	})
}

func TestHiveLoginAccounts_PersistentAgent(t *testing.T) {
	svc, rt := newAgentService(t)
	agents := accountAgents{rt, &accountTokens{tokens: map[string]time.Time{"cl": time.Now()}, keys: map[string]bool{}}}
	hive := &fakeResolver{set: candidateSet(chatGPT("gpt"), login("cl", "claude-agent-acp"))}
	defaults := svc.workers.defaults
	defaults.Image = "acp"
	defaults.Routing = &RoutingDefaults{Resolver: keyedResolver{hive, agents.keys}}
	svc.WithWorkers(agents, defaults)
	svc.workers.sync = true
	res, err := svc.StartAgent(t.Context(), "a1", &domain.AgentWakeSpec{Env: map[string]string{"ROLE": "r", "ADJUTANT_CLAUDE_CREDENTIALS_FILE": "/x"}})
	if err != nil || res.Status != domain.WakeStatusWaking || len(rt.created) != 1 {
		t.Fatalf("%+v, %v", res, err)
	}
	cs := rt.created[0]
	if cs.Account == nil || cs.Account.CredentialRef != "cl" || cs.Account.Harness != "claude-agent-acp" || cs.Image != "acp" || cs.Env["ROLE"] != "r" {
		t.Errorf("spec = %+v", cs)
	}
	if _, ok := cs.Env["ADJUTANT_CLAUDE_CREDENTIALS_FILE"]; ok || cs.Env["ADJUTANT_LOCAL_MODE"] != "true" {
		t.Errorf("env = %v", cs.Env)
	}
}
