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

// TestPRRework sends an item back with its pull request open and takes it
// through review and the gate again, to the same pull request and its merge;
// the old approval does not merge the new commit; a merge during the rework
// closes the item; and an item returns to triage and starts again.
func TestPRRework(t *testing.T) {
	sha := func(c string) string { return strings.Repeat(c, 40) }
	var mu sync.Mutex
	var writes []string
	prHead, publishCommit, prState, prMerged, opened := sha("a"), sha("a"), "open", false, 0
	// upstreamExists and branchHolds model Combine's publish: an existing
	// upstream branch is only replaced by a branch that holds its head, unless
	// force_with_lease names that head.
	upstreamExists, branchHolds := false, true
	var leases []string
	repo := harness.NewGitRepo(t, "acme/app")
	gitHandler := repo.Handler(t)
	var githubURL atomic.Value
	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		if r.URL.Path == "/api/v1/repos/acme/app/upstream/publish" {
			var in map[string]any
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for k := range in {
				if !slices.Contains([]string{"branch", "upstream_branch", "dry_run", "force_with_lease"}, k) {
					http.Error(w, "unknown field "+k, http.StatusBadRequest)
					return
				}
			}
			lease, _ := in["force_with_lease"].(string)
			mu.Lock()
			if upstreamExists && !branchHolds && lease != prHead {
				mu.Unlock()
				http.Error(w, "upstream branch is not an ancestor of the branch and the lease does not match", http.StatusConflict)
				return
			}
			writes = append(writes, "publish")
			leases = append(leases, lease)
			upstreamExists = true
			prHead = publishCommit // the push updates the PR branch on GitHub
			c := publishCommit
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"branch": "feat/x", "commit": c, "upstream_branch": "feat/x"})
			return
		}
		gitHandler.ServeHTTP(w, r)
	}))
	defer combineSrv.Close()
	var merged []string
	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet {
			writes = append(writes, r.Method+" "+r.URL.Path)
		}
		pr := func() {
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": prState, "merged": prMerged, "head": map[string]any{"ref": "feat/x", "sha": prHead}})
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/actions/runs", r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{}`))
			return
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`))
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /repos/acme/app/pulls":
			opened++
			w.WriteHeader(http.StatusCreated)
			pr()
		case "GET /repos/acme/app/pulls/7":
			pr()
		case "PUT /repos/acme/app/pulls/7/merge":
			var in struct {
				SHA string `json:"sha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.SHA != prHead {
				w.WriteHeader(http.StatusConflict)
				return
			}
			merged = append(merged, in.SHA)
			prState, prMerged = "closed", true
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha("9"), "merged": true})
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
	set := func(f func()) {
		mu.Lock()
		defer mu.Unlock()
		f()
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
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "t", "name": "rework",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master", "auto_close_on_pr_merge": true}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	tip := repo.Commit(t, "feat/x", "master", "work")
	newItem := func(transitions ...string) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": "X", "assigned_agent_id": "worker", "fields": map[string]any{"combine_branch": "feat/x"},
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: %d %s %v", status, body, err)
		}
		for _, tr := range transitions {
			must("items", "transition", item.ID, "--transition", tr)
		}
		return item.ID
	}
	step := func(id string) string {
		t.Helper()
		var item struct {
			CurrentStepID  string `json:"current_step_id"`
			ApprovedCommit string `json:"approved_commit"`
		}
		if status, body, err := c.GetJSON("/v1/items/"+id, &item); err != nil || status != http.StatusOK {
			t.Fatalf("get item: %d %s %v", status, body, err)
		}
		return item.CurrentStepID + "|" + item.ApprovedCommit
	}

	// CI fails at github_pr_open: send the item back with the PR open.
	id := newItem("trn_df_start", "trn_df_review", "trn_df_gate")
	must("approve", id)
	if w := takeWrites(); !slices.Equal(w, []string{"publish", "POST /repos/acme/app/pulls"}) {
		t.Fatalf("approving wrote %v", w)
	}
	rework := []string{"items", "transition", id, "--transition", "trn_df_pr_rework"}
	refused("requires a reason", rework...)
	asWorker := map[string]any{"transition_id": "trn_df_pr_rework", "reason": "CI failed: lint"}
	if status, out, _ := worker.PostJSON("/v1/items/"+id+"/transition", asWorker, nil); status != http.StatusForbidden {
		t.Errorf("worker rework = %d %s, want 403", status, out)
	}
	must(append(rework, "--reason", "CI failed: lint")...)
	if got := step(id); got != "stp_df_in_progress|" {
		t.Fatalf("after rework: %s", got)
	}
	// A hand-in without a new commit is refused.
	refused("sent back", "items", "transition", id, "--transition", "trn_df_review")

	// New commit, review, gate: the same PR is updated and merged.
	tip = repo.Commit(t, "feat/x", tip, "fix lint")
	set(func() { publishCommit = sha("b") })
	must("items", "transition", id, "--transition", "trn_df_review")
	must("items", "transition", id, "--transition", "trn_df_gate")
	set(func() { branchHolds = false }) // the worker rebased
	// The earlier approval does not pass the gate for the new commit.
	if got := step(id); got != "stp_df_publish_gate|" {
		t.Fatalf("at the gate: %s", got)
	}
	must("approve", id)
	if w := takeWrites(); !slices.Equal(w, []string{"publish"}) {
		t.Fatalf("approving again wrote %v, want only a publish and no second PR", w)
	}
	if got := step(id); got != "stp_df_github_pr_open|"+sha("b") {
		t.Fatalf("after the second approval: %s", got)
	}
	if want := []string{"", sha("a")}; !slices.Equal(leases, want) {
		t.Errorf("leases = %q, want %q: after a rebase only the head Flow knows is replaced", leases, want)
	}
	// Someone pushes another commit: only the approved one merges.
	set(func() { prHead = sha("c") })
	refused("not approved", "items", "transition", id, "--transition", "trn_df_merge")
	set(func() { prHead = sha("b") })
	must("items", "transition", id, "--transition", "trn_df_merge")
	if !slices.Equal(merged, []string{sha("b")}) || opened != 1 {
		t.Errorf("merged = %v, PRs opened = %d", merged, opened)
	}

	// The PR is merged during the rework: the item closes.
	set(func() {
		prHead, publishCommit, prState, prMerged = sha("a"), sha("a"), "open", false
		upstreamExists, branchHolds = false, true
	})
	id = newItem("trn_df_start", "trn_df_review", "trn_df_gate")
	must("approve", id)
	must("items", "transition", id, "--transition", "trn_df_pr_rework", "--reason", "conflict")
	set(func() { prState, prMerged = "closed", true })
	must("items", "sync", id)
	if got := step(id); !strings.HasPrefix(got, "stp_df_done|") {
		t.Errorf("after the merge during rework: %s", got)
	}

	// Someone pushed to the PR branch during the rework. If the Combine branch
	// contains that commit, publishing is a normal push; if not, it is refused.
	set(func() {
		prHead, publishCommit, prState, prMerged = sha("a"), sha("a"), "open", false
		upstreamExists, branchHolds, leases = false, true, nil
	})
	id = newItem("trn_df_start", "trn_df_review", "trn_df_gate")
	must("approve", id)
	must("items", "transition", id, "--transition", "trn_df_pr_rework", "--reason", "CI failed")
	theirs := repo.Commit(t, "feat/x", tip, "pushed to the PR branch")
	repo.Commit(t, "feat/x", theirs, "rework")
	set(func() { prHead, publishCommit = theirs, sha("d") })
	must("items", "transition", id, "--transition", "trn_df_review")
	must("items", "transition", id, "--transition", "trn_df_gate")
	takeWrites()
	must("approve", id)
	if want := []string{"", ""}; !slices.Equal(leases, want) {
		t.Errorf("leases after an outside push = %q, want a normal push without a lease", leases)
	}
	if got := step(id); got != "stp_df_github_pr_open|"+sha("d") {
		t.Errorf("after publishing over an outside push: %s", got)
	}
	set(func() {
		prHead, publishCommit, prState, prMerged = sha("a"), sha("a"), "open", false
		upstreamExists, branchHolds, leases = false, true, nil
	})
	id = newItem("trn_df_start", "trn_df_review", "trn_df_gate")
	must("approve", id)
	must("items", "transition", id, "--transition", "trn_df_pr_rework", "--reason", "CI failed")
	repo.Commit(t, "feat/x", "feat/x", "more rework")
	set(func() { prHead, publishCommit = sha("e"), sha("f") }) // a commit Combine does not have
	must("items", "transition", id, "--transition", "trn_df_review")
	must("items", "transition", id, "--transition", "trn_df_gate")
	takeWrites()
	refused("does not contain", "approve", id)
	if w := takeWrites(); len(w) != 0 {
		t.Errorf("a refused publish wrote %v", w)
	}

	// Back to triage, then start again; the branch stays.
	id = newItem("trn_df_start")
	must("items", "transition", id, "--transition", "trn_df_requeue", "--reason", "Paused")
	if got := step(id); got != "stp_df_triage|" {
		t.Fatalf("after requeue: %s", got)
	}
	must("items", "transition", id, "--transition", "trn_df_start")
	must("items", "transition", id, "--transition", "trn_df_review")
	must("items", "transition", id, "--transition", "trn_df_review_requeue")
	if got := step(id); got != "stp_df_triage|" {
		t.Fatalf("after review requeue: %s", got)
	}
}
