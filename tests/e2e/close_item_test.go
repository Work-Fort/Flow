// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestCloseWithoutPublishing closes items from every step that allows it,
// through the real CLI, REST and MCP, and checks that only approving the gate
// publishes.
func TestCloseWithoutPublishing(t *testing.T) {
	var mu sync.Mutex
	var writes []string
	prState := "open"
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
			_ = json.NewEncoder(w).Encode(map[string]any{"branch": "feat/x", "commit": strings.Repeat("a", 40), "upstream_branch": "feat/x"})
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
		case "PATCH /repos/acme/app/pulls/7":
			prState = "closed"
			fallthrough
		case "POST /repos/acme/app/pulls", "GET /repos/acme/app/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": prState, "head": map[string]any{"ref": "feat/x", "sha": strings.Repeat("a", 40)}})
		case "POST /repos/acme/app/issues/7/comments":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer githubSrv.Close()
	githubURL.Store(githubSrv.URL)
	takeWrites := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := writes
		writes = nil
		return out
	}
	noWrites := func(after string) {
		t.Helper()
		if w := takeWrites(); len(w) != 0 {
			t.Errorf("%s wrote to a forge: %v", after, w)
		}
	}

	dir := t.TempDir()
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineSrv.URL, "--github-api-url", githubSrv.URL))
	defer env.Cleanup(t)
	leadToken := env.Daemon.SignJWT("usr-lead", "lead", "Lead", "user")
	tok := filepath.Join(dir, "lead")
	if err := os.WriteFile(tok, []byte(leadToken), 0o600); err != nil {
		t.Fatal(err)
	}
	lead := func(args ...string) (int, string, string) {
		return runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
			[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tok}, args...)
	}
	must := func(args ...string) string {
		t.Helper()
		code, out, errOut := lead(args...)
		if code != 0 {
			t.Fatalf("flow %v exited %d: %s%s", args, code, out, errOut)
		}
		return out
	}
	refused := func(want string, args ...string) {
		t.Helper()
		if code, _, errOut := lead(args...); code == 0 || !strings.Contains(errOut, want) {
			t.Errorf("flow %v: code=%d, error %q lacks %q", args, code, errOut, want)
		}
	}

	c := harness.NewClient(env.Daemon.BaseURL(), leadToken)
	worker := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-worker", "worker", "Worker", "user"))
	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "t", "name": "close",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	repo.Branch(t, "feat/x", true)
	itemAfter := func(transitions ...string) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": "X", "assigned_agent_id": "worker",
			"fields": map[string]any{"combine_branch": "feat/x", "github_issue_number": 3},
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: %d %s %v", status, body, err)
		}
		for _, tr := range transitions {
			must("items", "transition", item.ID, "--transition", tr)
		}
		return item.ID
	}
	assertDone := func(id, transition string) {
		t.Helper()
		out := must("items", "history", id, "--json")
		for _, want := range []string{transition, "stp_df_done", "Superseded"} {
			if !strings.Contains(out, want) {
				t.Errorf("history of %s lacks %q: %s", id, want, out)
			}
		}
	}

	// Triage, with the CLI.
	id := itemAfter()
	refused("requires a reason", "items", "transition", id, "--transition", "trn_df_triage_close")
	refused("requires a reason", "items", "transition", id, "--transition", "trn_df_triage_close", "--reason", "  ")
	must("items", "transition", id, "--transition", "trn_df_triage_close", "--reason", "Superseded")
	assertDone(id, "trn_df_triage_close")

	// In progress, without any commits on the branch.
	id = itemAfter("trn_df_start")
	must("items", "update", id, "--fields-patch", `{"combine_branch":"feat/none"}`)
	refused("requires a reason", "items", "transition", id, "--transition", "trn_df_progress_close")
	must("items", "transition", id, "--transition", "trn_df_progress_close", "--reason", "Superseded")
	assertDone(id, "trn_df_progress_close")

	// Local review, with REST. The worker cannot pass as the lead.
	id = itemAfter("trn_df_start", "trn_df_review")
	body := map[string]any{"transition_id": "trn_df_review_close", "reason": "Superseded"}
	asLead := map[string]any{"transition_id": "trn_df_review_close", "reason": "Superseded", "actor_agent_id": "lead"}
	for _, b := range []map[string]any{body, asLead} {
		if status, out, _ := worker.PostJSON("/v1/items/"+id+"/transition", b, nil); status != http.StatusForbidden {
			t.Errorf("worker close = %d %s, want 403", status, out)
		}
	}
	if status, out, err := c.PostJSON("/v1/items/"+id+"/transition", body, nil); err != nil || status != http.StatusOK {
		t.Fatalf("close: %d %s %v", status, out, err)
	}
	assertDone(id, "trn_df_review_close")

	// The gate, with MCP.
	mcp := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", leadToken)
	if err := mcp.Initialize(); err != nil {
		t.Fatal(err)
	}
	id = itemAfter("trn_df_start", "trn_df_review", "trn_df_gate")
	refused("gate step requires approval", "items", "transition", id, "--transition", "trn_df_publish", "--reason", "Superseded")
	args := map[string]any{"id": id, "transition_id": "trn_df_gate_close", "actor_agent_id": "lead", "actor_role_id": ""}
	if _, err := mcp.Call("transition_work_item", args); err == nil || !strings.Contains(err.Error(), "requires a reason") {
		t.Errorf("MCP close without a reason: %v", err)
	}
	args["reason"] = "Superseded"
	if _, err := mcp.Call("transition_work_item", args); err != nil {
		t.Fatal(err)
	}
	assertDone(id, "trn_df_gate_close")
	noWrites("closing")

	// Approving the gate still publishes; the open PR must be closed first.
	id = itemAfter("trn_df_start", "trn_df_review", "trn_df_gate")
	must("approve", id)
	if w := takeWrites(); !slices.Equal(w, []string{"publish", "POST /repos/acme/app/pulls"}) {
		t.Fatalf("approving the gate wrote %v", w)
	}
	closePR := []string{"items", "transition", id, "--transition", "trn_df_pr_close", "--reason", "Superseded"}
	refused("flow items close-pr "+id, closePR...)
	noWrites("the refused close")
	must("items", "close-pr", id, "--comment", "Superseded.")
	takeWrites()
	must(closePR...)
	assertDone(id, "trn_df_pr_close")
	noWrites("closing after the PR")
}
