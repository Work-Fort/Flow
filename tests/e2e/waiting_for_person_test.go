// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWaitingForPerson assigns items to a person: auto start passes them over,
// entering a worker step starts no worker, and each gets one notice. Assigning
// an agent makes them eligible again.
func TestWaitingForPerson(t *testing.T) {
	nexus := newStatefulNexus("")
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	hive := harness.NewFakeHive()
	hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "sub-kaz", Username: "kaz"},
		harness.HivePrincipal{Kind: "agent", Principal: "ag-dev", Username: "app-dev"})
	hiveURL, stopHive := hive.Start()
	t.Cleanup(stopHive)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--hive-url", hiveURL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	type created struct {
		ID string `json:"id"`
	}
	instance := func(name string, autoStart any) string {
		t.Helper()
		var out created
		expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name,
			"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{
				"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "notify_channel": "person-chan",
				"auto_start": autoStart, "max_parallel": 5}}}}, &out)
		return out.ID
	}
	item := func(inst, title, assignee string) string {
		t.Helper()
		var out created
		expect(t, c, http.StatusCreated, "POST", "/v1/instances/"+inst+"/items", map[string]any{
			"title": title, "assigned_agent_id": assignee,
			"fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"}}, &out)
		return out.ID
	}
	step := func(id string) string {
		t.Helper()
		var out struct {
			Step string `json:"current_step_id"`
		}
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id, nil, &out)
		return out.Step
	}
	state := func(id string) string {
		t.Helper()
		var out struct {
			State  string `json:"state"`
			Person string `json:"waiting_for_person"`
		}
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id+"/worker", nil, &out)
		if out.State == "waiting_for_person" && out.Person != "kaz" {
			t.Errorf("waiting_for_person = %q", out.Person)
		}
		return out.State
	}
	notices := func(id string) int {
		n := 0
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "person-chan" && strings.Contains(m.Body, "No worker started for "+id) && strings.Contains(m.Body, "kaz is assigned") {
				n++
			}
		}
		return n
	}

	auto, manual := instance("auto", true), instance("manual", false)
	theirs := item(auto, "Theirs", "kaz") // stored as sub-kaz
	other := item(auto, "Other", "app-dev")
	eventually(t, "the agent's item to start", func() bool { return state(other) == "running" })
	eventually(t, "the notice", func() bool { return notices(theirs) == 1 })
	if s := step(theirs); s != "stp_df_triage" || state(theirs) != "waiting_for_person" {
		t.Errorf("auto start: step %s, state %s", s, state(theirs))
	}

	moved := item(manual, "Moved", "kaz")
	moveItem(t, c, moved, "trn_df_start")
	eventually(t, "the skipped start", func() bool { return state(moved) == "waiting_for_person" && notices(moved) == 1 })
	if s := step(moved); s != "stp_df_in_progress" {
		t.Errorf("moved item at %s", s)
	}
	if status, body, err := c.PostJSON("/v1/items/"+moved+"/worker/restart", map[string]any{}, nil); err != nil || status < 400 || status >= 500 {
		t.Errorf("restart: status=%d body=%s err=%v", status, body, err)
	}
	time.Sleep(300 * time.Millisecond) // give a wrong start a chance to show
	if _, _, n := nexus.snapshot(); n != 1 {
		t.Errorf("VMs created = %d, want 1", n)
	}

	for _, id := range []string{theirs, moved} {
		expect(t, c, http.StatusOK, "PATCH", "/v1/items/"+id, map[string]any{"assigned_agent_id": "app-dev"}, nil)
	}
	eventually(t, "auto start of the reassigned item", func() bool { return state(theirs) == "running" })
	if s := state(moved); s == "running" || s == "waiting_for_person" {
		t.Errorf("reassigned item in the worker step: %s", s)
	}
	if status, body, err := c.PostJSON("/v1/items/"+moved+"/worker/restart", map[string]any{}, nil); err != nil || status >= 300 {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "the restarted worker", func() bool { return state(moved) == "running" })
	if a, b := notices(theirs), notices(moved); a != 1 || b != 1 {
		t.Errorf("notices = %d and %d, want 1 each", a, b)
	}
}
