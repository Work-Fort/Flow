// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestApproveCommit_AfterPublishGate pushes a commit to an open PR and checks,
// through the real CLI, that Flow merges it only once a Lead approved it and its
// checks passed or were overridden.
func TestApproveCommit_AfterPublishGate(t *testing.T) {
	published, pushed, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	var mu sync.Mutex
	head, writes, merged, checksCreated := published, []string{}, "", false

	repo := harness.NewGitRepo(t, "acme/app")
	gitHandler := repo.Handler(t)
	// Flow reads, merges and closes PRs through Combine's upstream PR API,
	// served here from the GitHub fake.
	var githubURL atomic.Value
	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		if r.URL.Path == "/api/v1/repos/acme/app/upstream/publish" {
			mu.Lock()
			writes = append(writes, "publish")
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"branch": "feat/x", "commit": published, "upstream_branch": "feat/x"})
			return
		}
		gitHandler.ServeHTTP(w, r)
	}))
	defer combineSrv.Close()
	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /repos/acme/app/pulls", "GET /repos/acme/app/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "head": map[string]any{"ref": "feat/x", "sha": head},
				"base": map[string]any{"ref": "master", "sha": base}})
		case "GET /repos/acme/app/compare/" + published + "..." + pushed:
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ahead", "total_commits": 1,
				"commits": []map[string]any{{"sha": pushed, "commit": map[string]any{"message": "Fix CI\n\nDetails"}}}})
		case "GET /repos/acme/app/actions/runs", "GET /repos/acme/app/commits/" + pushed + "/status", "GET /repos/acme/app/commits/" + base + "/status":
			_, _ = w.Write([]byte(`{}`))
		case "GET /repos/acme/app/commits/" + base + "/check-runs":
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`))
		case "GET /repos/acme/app/commits/" + pushed + "/check-runs":
			if !checksCreated {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"},
				{"name":"visual","status":"completed","conclusion":"cancelled"},{"name":"NVDA","status":"completed","conclusion":"failure"}]}`))
		case "PUT /repos/acme/app/pulls/7/merge":
			var body struct {
				SHA string `json:"sha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			merged = body.SHA
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "merge1", "merged": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer githubSrv.Close()
	githubURL.Store(githubSrv.URL)

	dir := t.TempDir()
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineSrv.URL, "--github-api-url", githubSrv.URL))
	defer env.Cleanup(t)
	cli := func(user string) func(args ...string) (int, string, string) {
		tok := filepath.Join(dir, user)
		if err := os.WriteFile(tok, []byte(env.Daemon.SignJWT("usr-"+user, user, user, "user")), 0o600); err != nil {
			t.Fatal(err)
		}
		return func(args ...string) (int, string, string) {
			return runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
				[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tok}, args...)
		}
	}
	lead, worker := cli("lead"), cli("worker")
	must := func(args ...string) string {
		t.Helper()
		code, out, errOut := lead(args...)
		if code != 0 {
			t.Fatalf("flow %v exited %d: %s%s", args, code, out, errOut)
		}
		return out
	}

	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "lead", "Lead", "user"))
	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "t", "name": "approve-commit",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master", "non_blocking_checks": []string{"NVDA"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	repo.Branch(t, "feat/x", true)
	// A commit named at creation is not an approval either.
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "X", "assigned_agent_id": "worker",
		"fields": map[string]any{"combine_branch": "feat/x", "approved_commit": pushed, "published_commit": pushed},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}
	for _, tr := range []string{"trn_df_start", "trn_df_review", "trn_df_gate"} {
		must("items", "transition", item.ID, "--transition", tr)
	}
	must("approve", item.ID)

	mu.Lock()
	head, writes = pushed, nil
	mu.Unlock()

	// The worker tries every way to approve its own commit.
	if code, _, errOut := worker("approve", item.ID, "--commit", pushed); code == 0 || !strings.Contains(errOut, "own worker") {
		t.Fatalf("worker approved its own commit: code=%d %s", code, errOut)
	}
	if code, _, _ := worker("approve", item.ID, "--commit", pushed, "--agent-id", "lead"); code == 0 {
		t.Fatal("worker approved its own commit as the lead")
	}
	for _, flag := range []string{"--fields-patch", "--fields"} {
		if code, _, errOut := worker("items", "update", item.ID, flag, `{"approved_commit":"`+pushed+`","published_commit":"`+pushed+`","github_pr_head_sha":"`+pushed+`"}`); code != 0 {
			t.Fatalf("update %s: %s", flag, errOut)
		}
	}
	if status, _, _ := c.PatchJSON("/v1/items/"+item.ID, map[string]any{"approved_commit": pushed}, nil); status != http.StatusUnprocessableEntity {
		t.Fatalf("PATCH approved_commit = %d, want 422", status)
	}

	code, _, errOut := lead("items", "transition", item.ID, "--transition", "trn_df_merge")
	if code == 0 {
		t.Fatal("merged an unapproved commit")
	}
	for _, want := range []string{published, pushed, "bbbbbbb Fix CI", "flow approve " + item.ID + " --commit " + pushed} {
		if !strings.Contains(errOut, want) {
			t.Errorf("refusal lacks %q: %s", want, errOut)
		}
	}

	if code, _, _ := lead("approve", item.ID, "--commit", published); code == 0 {
		t.Fatal("approved a commit that is not the head")
	}
	if out := must("approve", item.ID, "--commit", pushed); !strings.Contains(out, "still at stp_df_github_pr_open") {
		t.Errorf("approve output = %q", out)
	}
	mu.Lock()
	if len(writes) != 0 {
		t.Errorf("wrote to a forge before the merge: %v", writes)
	}
	mu.Unlock()

	merge := []string{"items", "transition", item.ID, "--transition", "trn_df_merge"}
	if code, _, errOut = lead(merge...); code == 0 || !strings.Contains(errOut, "no checks yet") {
		t.Fatalf("merge before the checks exist: code=%d %s", code, errOut)
	}
	mu.Lock()
	checksCreated = true
	mu.Unlock()
	code, _, errOut = lead(append(merge, "--reason", "visual is broken")...)
	if code == 0 || !strings.Contains(errOut, "visual: cancelled") || strings.Contains(errOut, "NVDA") {
		t.Fatalf("merge with a cancelled check: code=%d %s", code, errOut)
	}
	if code, _, errOut = lead(append(merge, "--override-checks", "")...); code == 0 || !strings.Contains(errOut, "requires its own reason") {
		t.Fatalf("override without a reason: code=%d %s", code, errOut)
	}
	must(append(merge, "--override-checks", "visual is broken")...)
	mu.Lock()
	defer mu.Unlock()
	if merged != pushed {
		t.Fatalf("merged %q, want %q", merged, pushed)
	}
	var audit struct {
		Events []struct {
			AgentID string `json:"agent_id"`
		} `json:"events"`
	}
	if status, body, err := c.GetJSON("/v1/audit?workflow_id="+inst.ID+"&event_type=forge_checks_overridden", &audit); err != nil || status != http.StatusOK ||
		len(audit.Events) != 1 || audit.Events[0].AgentID != "lead" {
		t.Fatalf("override audit: %d %s %v", status, body, err)
	}
}
