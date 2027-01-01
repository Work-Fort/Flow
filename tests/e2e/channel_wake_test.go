// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// A person's post in a channel that wakes a sleeping agent starts it once, also
// when the same post comes again as a mention. A post of an agent starts nobody,
// and neither does one for an identity that workers run as, an agent that is
// switched off, unknown or without both wake spec and VM, or one whose event Sharkfin
// no longer stands by.
func TestChannelMessage_StartsAgentOnce(t *testing.T) {
	// Without a cooldown to speak of, only the message ID prevents a second start.
	e := harness.NewEnv(t, harness.WithEnvExtraArgs("--wake-cooldown=1ms"))
	t.Cleanup(func() { e.Cleanup(t) })
	agent := func(id, state string) harness.HivePrincipal {
		return harness.HivePrincipal{Kind: "agent", Principal: id, Username: id, AgentAccessState: state}
	}
	var principals []harness.HivePrincipal
	for _, id := range []string{"sleepy", "app-dev", "withdrawn", "last"} {
		e.Hive.AddSleepingAgent(id)
		principals = append(principals, agent(id, harness.AgentActive))
	}
	e.Hive.AddSleepingAgent("off")
	// "job" is an agent, but has neither wake spec nor VM.
	e.Hive.AddAgent(harness.HiveAgentWithRoles{HiveAgent: harness.HiveAgent{ID: "job", Name: "job"}})
	e.Hive.SetPrincipals(append(principals, agent("off", harness.AgentDisabled), agent("job", harness.AgentActive))...)
	e.Sharkfin.WithdrawWakes("withdrawn")
	c := harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "channel wakes",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"worker_identity": "app-dev"}}},
	}, nil)

	e.Sharkfin.ChannelMessage("sleepy", "home", 4, "agent")
	for _, id := range []string{"app-dev", "withdrawn", "off", "job", "unknown"} {
		e.Sharkfin.ChannelMessage(id, "home", 5, "user")
	}
	e.Sharkfin.ChannelMessage("sleepy", "home", 5, "user")
	eventually(t, "the reaction", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "home#5 ⏳") })
	e.Sharkfin.ChannelMessage("sleepy", "home", 5, "user")
	e.Sharkfin.MentionID("sleepy", "id-sleepy", "home", 5)
	// Flow reads the events in order, but handles them side by side: once the last
	// one is handled, the others get a moment more to start something wrongly.
	e.Sharkfin.ChannelMessage("last", "home", 6, "user")
	eventually(t, "the last agent to start", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "home#6 ⏳") })
	time.Sleep(500 * time.Millisecond)

	for id, want := range map[string]int{"sleepy": 1, "app-dev": 0, "withdrawn": 0, "off": 0, "job": 0, "unknown": 0, "last": 1} {
		if n := e.Hive.WakeCalls(id); n != want {
			t.Errorf("%s was started %d times, want %d", id, n, want)
		}
	}
	for _, id := range []string{"app-dev", "off", "job", "unknown"} {
		if slices.Contains(e.Sharkfin.WakeChecks(), id) {
			t.Errorf("Sharkfin was asked about %s, which Flow never starts", id)
		}
	}
	if !slices.Contains(e.Sharkfin.WakeChecks(), "withdrawn") {
		t.Error("Sharkfin was not asked about the withdrawn event")
	}
	if slices.Contains(e.Sharkfin.Reactions(), "home#4 ⏳") {
		t.Error("the agent's post got a reaction")
	}
}

// An agent that has a VM in Hive but no wake spec is started in that VM, unless
// it is switched off or workers run as it.
func TestChannelMessage_StartsAgentWithExistingVM(t *testing.T) {
	e := harness.NewEnv(t)
	t.Cleanup(func() { e.Cleanup(t) })
	var principals []harness.HivePrincipal
	for id, state := range map[string]string{"lead": harness.AgentActive, "app-dev": harness.AgentActive, "off": harness.AgentDisabled} {
		e.Hive.AddSleepingVM("id-"+id, "vm-"+id)
		principals = append(principals, harness.HivePrincipal{Kind: "agent", Principal: "id-" + id, Username: id, AgentAccessState: state})
	}
	e.Hive.SetPrincipals(principals...)
	c := harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "channel wakes",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"worker_identity": "app-dev"}}},
	}, nil)

	e.Sharkfin.ChannelMessage("app-dev", "home", 4, "user")
	e.Sharkfin.ChannelMessage("off", "home", 4, "user")
	e.Sharkfin.ChannelMessage("lead", "home", 5, "user")
	eventually(t, "the reaction", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "home#5 ⏳") })
	time.Sleep(500 * time.Millisecond) // the others are handled side by side

	if got := e.Hive.WakeReasons("id-lead"); !slices.Equal(got, []string{"channel_message"}) {
		t.Errorf("wakes of the lead = %q, want one channel_message", got)
	}
	if got := e.Sharkfin.WakeChecks(); !slices.Equal(got, []string{"lead"}) {
		t.Errorf("Sharkfin was asked about %q, want only the lead", got)
	}
	for _, id := range []string{"id-app-dev", "id-off"} {
		if n := e.Hive.WakeCalls(id); n != 0 {
			t.Errorf("%s was started %d times", id, n)
		}
	}
}
