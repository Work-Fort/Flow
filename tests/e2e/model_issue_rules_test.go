// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestModelIssueRules covers on: hive.model_issue end to end with a fake Hive
// and a fake Sharkfin: an open issue posts once, also after Flow restarts and
// after a failed read; a new issue posts; a Hive without the endpoint posts
// nothing.
func TestModelIssueRules(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--model-issue-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	issue := func(id, model string) map[string]any {
		return map[string]any{
			"id": id, "account": "claude-work", "model": model, "display_name": "Claude", "reason": "unavailable",
			"since":  "2027-01-22T12:00:00Z",
			"teams":  []map[string]any{{"id": "tm_1", "name": "WorkFort", "inheriting_agents": 12}},
			"agents": []map[string]any{{"id": "a1", "name": "hive-dev@everyone", "team_id": "tm_1"}},
		}
	}
	posts := func() []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "models" {
				out = append(out, m)
			}
		}
		return out
	}
	// An old Hive (404) and the rule in place: nothing is posted.
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "models", "name": "Models",
		"rules": []any{map[string]any{"key": "model_gone", "on": "hive.model_issue", "do": []any{map[string]any{"post": map[string]any{
			"channel": "models", "mentions": []string{"kaz"},
			"text": "{{model | code}} is {{reason}} on {{account | code}}; {{agent_count}} agents: {{affected}}",
		}}}}},
	}, nil); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	time.Sleep(500 * time.Millisecond)
	if n := len(posts()); n != 0 {
		t.Fatalf("posts from a Hive without the endpoint = %d, want 0", n)
	}

	// Hive now has an issue: one post, with the names made inert.
	env.Hive.SetModelIssues(http.StatusOK, []map[string]any{issue("mi_1", "claude-opus-4-5")})
	eventually(t, "the issue's post", func() bool { return len(posts()) == 1 })
	p := posts()[0]
	for _, want := range []string{"`claude-opus-4-5` is unavailable on `claude-work`", "13 agents", "team `WorkFort` (12 agents)"} {
		if !strings.Contains(p.Body, want) {
			t.Errorf("post %q lacks %q", p.Body, want)
		}
	}
	if strings.Contains(p.Body, "@everyone") {
		t.Errorf("post %q lets a name from Hive mention", p.Body)
	}

	// Failed reads, then the same issue again, then a restart: still one.
	env.Hive.SetModelIssues(http.StatusServiceUnavailable, nil)
	time.Sleep(400 * time.Millisecond)
	env.Hive.SetModelIssues(http.StatusForbidden, nil)
	time.Sleep(400 * time.Millisecond)
	env.Hive.SetModelIssues(http.StatusOK, []map[string]any{issue("mi_1", "claude-opus-4-5")})
	time.Sleep(400 * time.Millisecond)
	env.Daemon.Restart(t)
	time.Sleep(600 * time.Millisecond)
	if n := len(posts()); n != 1 {
		t.Fatalf("posts after failures, a repeat and a restart = %d, want 1", n)
	}

	// A new issue posts.
	env.Hive.SetModelIssues(http.StatusOK, []map[string]any{issue("mi_1", "claude-opus-4-5"), issue("mi_2", "claude-sonnet-4-5")})
	eventually(t, "the new issue's post", func() bool { return len(posts()) == 2 })
	time.Sleep(400 * time.Millisecond)
	if n := len(posts()); n != 2 {
		t.Fatalf("posts = %d, want 2", n)
	}
}
