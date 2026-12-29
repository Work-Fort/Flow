// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestMemoryReview runs a memory review end to end: Allot reports a quota reset,
// Flow builds the items of two teams with two agents each from Hive's directory,
// posts them bottom up, reports a stuck agent and posts the summary. Neither the
// next reads of Allot nor a restart start the run again.
func TestMemoryReview(t *testing.T) {
	reset := time.Now().Add(-time.Minute).UnixMilli()
	allot := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/pools" {
			http.NotFound(w, r)
			return
		}
		pool := func(account string) map[string]any {
			return map[string]any{"provider": "claude", "account": account, "fresh": false, "headroom": 0, "updatedAt": reset - 1000,
				"windows": []map[string]any{{"primary": true, "resetsAt": reset}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"pools": []any{pool("claude-work"), pool("claude-other")}})
	}))
	t.Cleanup(allot.Close)
	hive := harness.NewFakeHive()
	agent := func(name string, lead bool) harness.HivePrincipal {
		return harness.HivePrincipal{Kind: "agent", Principal: name, Username: name, IsLead: lead, AgentAccessState: harness.AgentActive}
	}
	aLead, aDev, bLead, bDev := agent("a-lead", true), agent("a-dev", false), agent("b-lead", true), agent("b-dev", false)
	old, gone := agent("a-old", false), agent("a-gone", false) // no memory; no principal
	hive.SetPrincipals(aLead, aDev, bLead, bDev, old)
	hive.SetMemory("a-old", 0)
	hive.SetTeams(
		harness.HiveTeam{ID: "tm_a", Slug: "a", Members: []harness.HivePrincipal{aLead, aDev, old, gone}, Projects: []harness.HiveProject{{ID: "prj_a", Name: "a"}}},
		harness.HiveTeam{ID: "tm_b", Slug: "b", Members: []harness.HivePrincipal{bLead, bDev}, Projects: []harness.HiveProject{{ID: "prj_b", Name: "b"}}})
	hiveURL, stopHive := hive.Start()
	t.Cleanup(stopHive)
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--hive-url", hiveURL, "--allot-url", allot.URL,
		"--auto-switch", "dry-run", "--auto-switch-interval", "100ms", "--stale-sweep-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	// Sharkfin refuses b-dev's ready post until the run is retried.
	var refusing atomic.Bool
	refusing.Store(true)
	env.Sharkfin.SetFault(func(body string) harness.NoticeFault {
		if refusing.Load() && strings.Contains(body, "💤") && strings.Contains(body, "@b-dev") {
			return harness.NoticeRefused
		}
		return 0
	})

	instance := func(review map[string]any) map[string]any {
		return map[string]any{
			"template_id": "tpl_builtin_memory_review", "team_id": "team-eng", "key": "naps", "name": "Naps",
			"integration_configs": []any{map[string]any{"adapter_type": "runtime", "config": map[string]any{"memory_review": review}}},
			"rules": []any{map[string]any{"key": "nap", "on": "allot.pool_reset", "when": `account == "claude-work"`,
				"do": []any{map[string]any{"memory_review": map[string]any{}}}}},
		}
	}
	expect(t, c, http.StatusUnprocessableEntity, "POST", "/v1/instances", instance(map[string]any{"channel": "dream"}), nil)
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", instance(map[string]any{
		"channel": "dream", "skill_doc": "doc_nap", "summary_owner": "a-lead", "timeouts": map[string]any{"agent": "10s"}}), &inst)

	type item struct {
		ID        string            `json:"id"`
		Assigned  string            `json:"assigned_agent_id"`
		Fields    map[string]string `json:"fields"`
		BlockedBy []string          `json:"blocked_by"`
	}
	load := func() map[string]item {
		t.Helper()
		var list []item
		expect(t, c, http.StatusOK, "GET", "/v1/instances/"+inst.ID+"/items", nil, &list)
		out := map[string]item{}
		for _, w := range list {
			out[w.Fields["memory_review_level"]+" "+w.Fields["memory_review_owner"]] = w
		}
		return out
	}
	posts := func(parts ...string) []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "dream" && !slices.ContainsFunc(parts, func(p string) bool { return !strings.Contains(m.Body, p) }) {
				out = append(out, m)
			}
		}
		return out
	}
	type ruleRun struct {
		ID       string   `json:"id"`
		Status   string   `json:"status"`
		Warnings []string `json:"warnings"`
		Retries  int      `json:"retries"`
	}
	run := func() ruleRun {
		t.Helper()
		var runs []ruleRun
		expect(t, c, http.StatusOK, "GET", "/v1/instances/naps/rule-runs", nil, &runs)
		if len(runs) != 1 {
			return ruleRun{}
		}
		return runs[0]
	}
	eventually(t, "the run's warning", func() bool { return run().Status == "succeeded" })
	if r := run(); len(posts("💤")) != 3 || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "HTTP 503: unavailable") {
		t.Fatalf("posts = %d, run = %+v", len(posts("💤")), r)
	}
	refusing.Store(false)
	expect(t, c, http.StatusAccepted, "POST", "/v1/instances/naps/rule-runs/"+run().ID+"/retry", nil, nil)
	eventually(t, "the retried run", func() bool { r := run(); return r.Status == "succeeded" && r.Retries == 1 && len(r.Warnings) == 0 })
	expect(t, c, http.StatusConflict, "POST", "/v1/instances/naps/rule-runs/"+run().ID+"/retry", nil, nil)
	eventually(t, "the agents' posts", func() bool { return len(posts("💤")) == 4 })
	items := load()
	if len(items) != 9 {
		t.Fatalf("items = %+v", items)
	}
	for name, blockers := range map[string][]string{
		"agent a-dev": {}, "team a": {"agent a-lead", "agent a-dev"}, "team b": {"agent b-lead", "agent b-dev"},
		"project a": {"team a"}, "project b": {"team b"}, "org the organization": {"project a", "project b"},
	} {
		var got item
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+items[name].ID, nil, &got)
		var want []string
		for _, b := range blockers {
			want = append(want, items[b].ID)
		}
		slices.Sort(want)
		slices.Sort(got.BlockedBy)
		if !slices.Equal(got.BlockedBy, want) {
			t.Errorf("%s is blocked by %v, want %v", name, got.BlockedBy, want)
		}
	}
	// ready checks the one ready post of an item and whom it mentions.
	ready := func(name, who string) {
		t.Helper()
		eventually(t, "the post of "+name, func() bool { return len(posts("💤", items[name].ID)) == 1 })
		if m := posts("💤", items[name].ID)[0]; !slices.Equal(m.Mentions, []string{who}) || items[name].Assigned != who {
			t.Errorf("%s: mentions %v, assigned to %q, want %s", name, m.Mentions, items[name].Assigned, who)
		}
	}
	move := func(name string, body map[string]any, status int) {
		t.Helper()
		expect(t, c, status, "POST", "/v1/items/"+items[name].ID+"/transition", body, nil)
	}
	done := func(name, report string) {
		t.Helper()
		move(name, map[string]any{"transition_id": "done", "report": report}, http.StatusOK)
	}
	for _, a := range []string{"a-lead", "a-dev", "b-lead", "b-dev"} {
		ready("agent "+a, a)
	}
	done("agent a-lead", "merged=2 deleted=1")
	done("agent a-dev", "promoted=1")
	ready("team a", "a-lead")
	done("agent b-lead", "merged=1")

	// b-dev is stuck: its Lead is told once, and skips it with a reason.
	eventually(t, "the late post", func() bool { return len(posts("⏰", items["agent b-dev"].ID)) == 1 })
	if m := posts("⏰", items["agent b-dev"].ID)[0]; !slices.Equal(m.Mentions, []string{"b-lead"}) {
		t.Errorf("late post mentions %v", m.Mentions)
	}
	if n := len(posts(items["team b"].ID)); n != 0 {
		t.Errorf("team b was posted %d times while blocked", n)
	}
	move("agent b-dev", map[string]any{"transition_id": "skip"}, http.StatusBadRequest)
	move("agent b-dev", map[string]any{"transition_id": "skip", "reason": "no answer"}, http.StatusOK)
	ready("team b", "b-lead")

	env.Daemon.Restart(t)
	c = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	done("team a", "promoted=1")
	ready("project a", "a-lead")
	done("team b", "merged=0")
	ready("project b", "b-lead")
	done("project a", "merged=0")
	done("project b", "flagged=1")
	ready("org the organization", "a-lead")
	done("org the organization", "merged=1")
	eventually(t, "the summary", func() bool {
		return len(posts("🌅", "`claude-work`", "merged 4, promoted 2, corrected 0, deleted 1, flagged 1", "Skipped: agent `b-dev`")) == 1
	})
	time.Sleep(500 * time.Millisecond) // several more reads of the same reset
	if n := len(load()); n != 9 || len(posts("💤")) != 9 || len(posts("⏰")) != 1 || len(posts("🌅")) != 1 {
		t.Errorf("items = %d, posts = %d ready, %d late, %d summaries", n, len(posts("💤")), len(posts("⏰")), len(posts("🌅")))
	}
}
