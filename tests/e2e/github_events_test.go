// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestGitHubEvents_FeedToSharkfin covers GitHub events from Combine's feed to
// Sharkfin: a silent first sync, routing and mentions, and no loss or
// duplicates when Sharkfin fails and the daemon is killed mid-feed.
func TestGitHubEvents_FeedToSharkfin(t *testing.T) {
	combine := &harness.FakeCombine{Repo: "demo"}
	issue := func(n int, title, association string) map[string]any {
		return map[string]any{"type": "issue", "action": "opened", "number": n, "title": title, "actor": "octocat",
			"author_association": association, "url": "https://github.com/acme/demo/issues/1"}
	}
	backfill := issue(1, "ancient", "MEMBER")
	backfill["backfill"] = true
	combine.Append(backfill)
	combine.Append(issue(2, "before opt-in", "MEMBER"))
	combine.Append(issue(3, "also before opt-in", "MEMBER"))
	combineURL, stopCombine := combine.Start()
	t.Cleanup(stopCombine)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/repos/acme/demo/issues/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"number":10,"body":"issue body"}`))
	}))
	t.Cleanup(github.Close)

	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--combine-url", combineURL, "--github-api-url", github.URL, "--github-events-interval", "50ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "events",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "demo"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/demo", "default_base": "master", "events": true}},
			{"adapter_type": "runtime", "config": map[string]any{"notify_mentions": []string{"@demo-lead", "unknown-lead"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	type workItem struct {
		Title         string `json:"title"`
		Description   string `json:"description"`
		CurrentStepID string `json:"current_step_id"`
	}
	items := func() []workItem {
		t.Helper()
		var out []workItem
		if status, body, err := c.GetJSON("/v1/instances/"+inst.ID+"/items", &out); err != nil || status != http.StatusOK {
			t.Fatalf("list items: status=%d body=%s err=%v", status, body, err)
		}
		return out
	}

	eventually(t, "first sync", combine.CaughtUp)
	if msgs := env.Sharkfin.Messages(); len(msgs) != 0 || len(items()) != 0 {
		t.Fatalf("first sync posted %+v, created %+v", msgs, items())
	}

	// Sharkfin stores the CI notice but its reply is lost, and it refuses
	// everything after that. Then the daemon is killed.
	env.Sharkfin.SetFault(func(body string) harness.NoticeFault {
		switch {
		case strings.Contains(body, "CI failed"):
			return harness.NoticeReplyLost
		case strings.Contains(body, "New issue"):
			return 0
		}
		return harness.NoticeRefused
	})
	combine.Append(issue(10, "crash on start @all", "MEMBER"))
	combine.Append(issue(11, "buy my stuff", "NONE"))
	combine.Append(map[string]any{"type": "workflow_run", "action": "completed", "result": "failure", "title": "Build", "commit_sha": "abc1234def", "branch": "master", "run_id": 5, "run_attempt": 1})
	combine.Append(map[string]any{"type": "ci", "action": "completed", "result": "failure", "commit_sha": "abc1234def", "branch": "master", "run_attempt": 1})
	combine.Append(map[string]any{"type": "pull_request", "action": "merged", "number": 12, "title": "Add @demo-lead", "author_association": "OWNER", "commit_sha": "fff"})
	combine.Append(map[string]any{"type": "release", "action": "ready", "tag": "v1.0.0"})
	eventually(t, "CI notice", func() bool { return len(env.Sharkfin.Messages()) == 3 })
	env.Daemon.Restart(t)
	env.Sharkfin.SetFault(nil)
	eventually(t, "feed handled after restart", combine.CaughtUp)
	time.Sleep(200 * time.Millisecond) // a few more polls must not post again

	msgs := env.Sharkfin.Messages()
	want := []struct {
		text string
		wake bool
	}{
		{"`crash on start @all`", true},
		{"from outside the team", true},
		{"Failed: `Build`", true},
		{"merged: `Add @demo-lead`", false},
		{"is ready: its release workflow finished.", true},
	}
	if len(msgs) != len(want) {
		t.Fatalf("messages = %+v, want %d", msgs, len(want))
	}
	for i, w := range want {
		m := msgs[i]
		mentions := []string{}
		if w.wake {
			mentions = []string{"demo-lead", "unknown-lead"}
		}
		if m.Channel != "demo" || !strings.Contains(m.Body, w.text) || strings.Contains(m.Body, "buy my stuff") ||
			m.Mentions == nil || !slices.Equal(m.Mentions, mentions) || !strings.HasSuffix(m.IdempotencyKey, ":demo") {
			t.Errorf("message %d = %+v, want %q", i, m, w.text)
		}
	}

	got := items()
	if len(got) != 1 || got[0].Title != "crash on start @all" || got[0].CurrentStepID != "stp_df_triage" || !strings.Contains(got[0].Description, "issue body") {
		t.Fatalf("items = %+v, want one triage item for the team issue", got)
	}

	var audit struct {
		Events []struct {
			Type string `json:"type"`
		} `json:"events"`
	}
	if status, body, err := c.GetJSON("/v1/audit/_diag/by-workflow/"+inst.ID, &audit); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
	}
	if !slices.ContainsFunc(audit.Events, func(e struct {
		Type string `json:"type"`
	}) bool {
		return e.Type == "chat_mention_unresolved"
	}) {
		t.Fatal("unresolved mention was not audited")
	}
}
