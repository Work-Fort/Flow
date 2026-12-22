// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestHandInNotice_PingsLead hands an item in twice through the real daemon,
// with workers and GitHub events off. The first notice's reply is lost, so it
// is retried without a duplicate; the last one never arrives and is audited.
func TestHandInNotice_PingsLead(t *testing.T) {
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "notice",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
			{"adapter_type": "runtime", "config": map[string]any{"notify_mentions": []string{"app-lead"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Add retries"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	if status, body, _ := c.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_review"}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("hand-in without a branch: status=%d body=%s", status, body)
	}
	if status, body, err := c.PatchJSON("/v1/items/"+item.ID, map[string]any{"fields_patch": map[string]any{"combine_branch": "feat/w"}}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("set branch: status=%d body=%s err=%v", status, body, err)
	}

	posts := make(chan struct{}, 10)
	first := true // the fake calls the hook under its lock
	env.Sharkfin.SetFault(func(string) harness.NoticeFault {
		posts <- struct{}{}
		if first {
			first = false
			return harness.NoticeReplyLost
		}
		return 0
	})
	moveItem(t, c, item.ID, "trn_df_review")
	eventually(t, "retry of the lost reply", func() bool { return len(posts) == 2 })
	msgs := env.Sharkfin.Messages()
	want := "@app-lead 📥 " + item.ID + " (Add retries) is ready for review. Branch: feat/w."
	if len(msgs) != 1 || msgs[0].Channel != "app" || msgs[0].Body != want || !slices.Equal(msgs[0].Mentions, []string{"app-lead"}) {
		t.Fatalf("messages = %+v, want one in app: %q", msgs, want)
	}

	rework := func(commit string) {
		t.Helper()
		moveItem(t, c, item.ID, "trn_df_gate")
		if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/reject", map[string]any{"agent_id": "lead", "comment": "rework"}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("reject: status=%d body=%s err=%v", status, body, err)
		}
		repo.Commit(t, "feat/w", "feat/w", commit)
	}
	rework("rework 1")
	moveItem(t, c, item.ID, "trn_df_review")
	eventually(t, "second notice", func() bool { return len(env.Sharkfin.Messages()) == 2 })
	if msgs = env.Sharkfin.Messages(); msgs[1].Body != want || msgs[0].IdempotencyKey == msgs[1].IdempotencyKey {
		t.Fatalf("messages = %+v, want a second notice with its own key", msgs)
	}

	rework("rework 2")
	env.Sharkfin.SetFault(func(string) harness.NoticeFault { return harness.NoticeRefused })
	moveItem(t, c, item.ID, "trn_df_review") // still succeeds
	eventually(t, "failure audit", func() bool {
		status, body, err := c.GetJSON("/v1/audit?workflow_id="+inst.ID+"&event_type=hand_in_notice_failed", nil)
		return err == nil && status == http.StatusOK && strings.Contains(string(body), `"hand_in_notice_failed"`)
	})
	if n := len(env.Sharkfin.Messages()); n != 2 {
		t.Fatalf("messages = %d, want 2", n)
	}
}

// TestHandInNotice_Report hands an item in with a report: the report is
// redacted, kept on the history and shown under the ready-for-review notice.
// A transition without a report is unchanged, and one over 16 KiB is refused.
func TestHandInNotice_Report(t *testing.T) {
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "report",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Add retries", "fields": map[string]any{"combine_branch": "feat/w"},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start") // no report: unchanged

	tooLarge := strings.Repeat("a", 16<<10+1)
	if status, body, _ := c.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_review", "report": tooLarge}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("over-size report: status=%d body=%.200s", status, body)
	}

	report := "## Report\n\n- tests pass\n- token sfk_abcdefghijkl was used"
	if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_review", "report": report}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("hand-in: status=%d body=%s err=%v", status, body, err)
	}
	redacted := "## Report\n\n- tests pass\n- token [REDACTED:sharkfin_key] was used"

	eventually(t, "hand-in notice", func() bool { return len(env.Sharkfin.Messages()) == 1 })
	want := "📥 " + item.ID + " (Add retries) is ready for review. Branch: feat/w.\n\n" + redacted
	if msgs := env.Sharkfin.Messages(); msgs[0].Body != want {
		t.Fatalf("notice = %q, want %q", msgs[0].Body, want)
	}

	var hist []struct {
		TransitionID string  `json:"transition_id"`
		Report       *string `json:"report"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/history", &hist); err != nil || status != http.StatusOK {
		t.Fatalf("history: status=%d body=%s err=%v", status, body, err)
	}
	if len(hist) != 2 || hist[0].TransitionID != "trn_df_start" || hist[0].Report != nil ||
		hist[1].TransitionID != "trn_df_review" || hist[1].Report == nil || *hist[1].Report != redacted {
		t.Fatalf("history = %+v", hist)
	}
}
