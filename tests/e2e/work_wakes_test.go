// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// Work and schedules start a sleeping agent through Hive, once; an agent with
// an open wake stream only gets the wake.
func TestWorkWakes_StartSleepingLead(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--schedule-tick-interval=100ms", "--wake-keepalive=500ms"))
	defer env.Cleanup(t)
	for _, id := range []string{"app-lead", "beat-agent", "awake-agent"} {
		env.Hive.AddSleepingAgent(id)
	}
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))
	leadToken := env.Daemon.SignJWT("app-lead", "app-lead", "Lead", "agent")

	type instance struct {
		ID       string   `json:"id"`
		Lead     string   `json:"lead"`
		Warnings []string `json:"warnings"`
	}
	var inst, got instance
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "led",
	}, &inst)
	expect(t, c, http.StatusOK, "GET", "/v1/instances/"+inst.ID, nil, &got)
	if got.Lead != "" || len(got.Warnings) != 1 {
		t.Fatalf("instance without a lead = %+v", got)
	}
	got = instance{}
	expect(t, c, http.StatusOK, "PATCH", "/v1/instances/"+inst.ID, map[string]any{"lead": "app-lead"}, &got)
	if got.Lead != "app-lead" || len(got.Warnings) != 0 {
		t.Fatalf("instance with a lead = %+v", got)
	}
	expect(t, c, http.StatusOK, "PATCH", "/v1/instances/"+inst.ID, map[string]any{"name": "still led"}, &got)
	if got.Lead != "app-lead" {
		t.Fatalf("an unrelated change removed the lead: %+v", got)
	}

	var item struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Look", "assigned_agent_id": "app-lead"}, &item)
	eventually(t, "Hive to be asked to start the lead", func() bool { return env.Hive.WakeCalls("app-lead") == 1 })

	// The started runner replays the wake.
	stream := openWakeStream(t, env.Daemon.BaseURL(), leadToken, "/v1/agents/me/wakes/stream", "")
	if w := nextWake(t, stream, 10*time.Second); w.Data.Reason != "work" || w.Data.AgentID != "app-lead" {
		t.Fatalf("wake = %+v", w)
	}

	expect(t, c, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"agent_id": "beat-agent", "run_at": time.Now().UTC().Format(time.RFC3339Nano), "prompt": "beat",
	}, nil)
	eventually(t, "the schedule to start its agent", func() bool { return env.Hive.WakeCalls("beat-agent") == 1 })

	awake := openWakeStream(t, env.Daemon.BaseURL(), env.Daemon.SignJWT("awake-agent", "awake-agent", "Awake", "agent"), "/v1/agents/me/wakes/stream", "")
	expect(t, c, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"agent_id": "awake-agent", "run_at": time.Now().UTC().Format(time.RFC3339Nano), "prompt": "beat",
	}, nil)
	nextWake(t, awake, 10*time.Second)
	time.Sleep(time.Second)
	for id, want := range map[string]int{"app-lead": 1, "beat-agent": 1, "awake-agent": 0} {
		if n := env.Hive.WakeCalls(id); n != want {
			t.Errorf("%s: %d wake calls, want %d", id, n, want)
		}
	}
}
