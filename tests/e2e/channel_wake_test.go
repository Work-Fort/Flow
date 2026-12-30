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
// when the same post comes again as a mention. A post of an agent and one for an
// identity that workers run as start nobody.
func TestChannelMessage_StartsAgentOnce(t *testing.T) {
	// Without a cooldown to speak of, only the message ID prevents a second start.
	e := harness.NewEnv(t, harness.WithEnvExtraArgs("--wake-cooldown=1ms"))
	t.Cleanup(func() { e.Cleanup(t) })
	for _, id := range []string{"sleepy", "app-dev", "last"} {
		e.Hive.AddSleepingAgent(id)
	}
	c := harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "channel wakes",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"worker_identity": "app-dev"}}},
	}, nil)

	e.Sharkfin.ChannelMessage("sleepy", "home", 4, "agent")
	e.Sharkfin.ChannelMessage("app-dev", "home", 5, "user")
	e.Sharkfin.ChannelMessage("sleepy", "home", 5, "user")
	eventually(t, "the reaction", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "home#5 ⏳") })
	e.Sharkfin.ChannelMessage("sleepy", "home", 5, "user")
	e.Sharkfin.MentionID("sleepy", "id-sleepy", "home", 5)
	// Flow reads the events in order, but handles them side by side: once the last
	// one is handled, the others get a moment more to start something wrongly.
	e.Sharkfin.ChannelMessage("last", "home", 6, "user")
	eventually(t, "the last agent to start", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "home#6 ⏳") })
	time.Sleep(500 * time.Millisecond)

	for id, want := range map[string]int{"sleepy": 1, "app-dev": 0, "last": 1} {
		if n := e.Hive.WakeCalls(id); n != want {
			t.Errorf("%s was started %d times, want %d", id, n, want)
		}
	}
	if slices.Contains(e.Sharkfin.Reactions(), "home#4 ⏳") {
		t.Error("the agent's post got a reaction")
	}
}
