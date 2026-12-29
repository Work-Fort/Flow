// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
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

// TestBuildOwner checks who Flow names as the owner of a Nexus job that uploads
// its outputs: whoever took the transition or merged the pull request through
// Flow, whatever the job document and the item's fields say. Without such a
// person or agent no job is submitted.
func TestBuildOwner(t *testing.T) {
	sha, base := strings.Repeat("a", 40), strings.Repeat("c", 40)
	var mu sync.Mutex
	pulls, mergedPulls := 0, map[int]bool{}
	repo := harness.NewGitRepo(t, "acme/app")
	gitHandler := repo.Handler(t)
	var githubURL atomic.Value
	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if harness.ServeUpstreamPRsViaGitHub(w, r, func() string { return githubURL.Load().(string) }) {
			return
		}
		if r.URL.Path == "/api/v1/repos/acme/app/upstream/publish" {
			_ = json.NewEncoder(w).Encode(map[string]any{"branch": "feat/x", "commit": sha, "upstream_branch": "feat/x"})
			return
		}
		gitHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(combineSrv.Close)
	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		pull := func(n int) {
			state := "open"
			if mergedPulls[n] {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"number": n, "state": state, "merged": mergedPulls[n], "merge_commit_sha": sha,
				"head": map[string]any{"ref": "feat/x", "sha": sha}, "base": map[string]any{"ref": "master", "sha": base}})
		}
		var n int
		switch path := strings.TrimPrefix(r.URL.Path, "/repos/acme/app/"); {
		case r.Method == http.MethodPost && path == "pulls":
			pulls++
			pull(pulls)
		case r.Method == http.MethodPut && strings.HasSuffix(path, "/merge"):
			_, _ = fmt.Sscanf(path, "pulls/%d/merge", &n)
			mergedPulls[n] = true
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "merged": true})
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci","status":"completed","conclusion":"success"}]}`))
		case r.Method == http.MethodGet && (strings.HasSuffix(path, "/status") || path == "actions/runs"):
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodGet && strings.HasPrefix(path, "pulls/"):
			_, _ = fmt.Sscanf(path, "pulls/%d", &n)
			pull(n)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(githubSrv.Close)
	githubURL.Store(githubSrv.URL)

	nexus, nexusURL := newNexusJobsFake(t)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combineSrv.URL, "--github-api-url", githubSrv.URL,
		"--schedule-tick-interval=100ms", "--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "agt-builder", Username: "builder", AgentAccessState: harness.AgentActive},
		harness.HivePrincipal{Kind: "user", Principal: "usr-dev", Username: "dev"})
	client := func(id, name, typ string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT(id, name, name, typ))
	}
	dev, lead := client("usr-dev", "dev", "user"), client("usr-lead", "lead", "user")
	builder := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignClaims(map[string]any{
		"sub": "agt-builder", "aud": "flow", "preferred_username": "builder", "type": "agent"}))

	var made struct {
		ID string `json:"id"`
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "build-owner"}, &made)
	tpl := made.ID
	step := func(id string, pos int) map[string]any {
		return map[string]any{"id": "stp_bo_" + id, "key": id, "name": id, "type": "task", "position": pos}
	}
	tr := func(id, from, to string) map[string]any {
		return map[string]any{"id": "trn_bo_" + id, "key": id, "name": id, "from_step_id": "stp_bo_" + from, "to_step_id": "stp_bo_" + to}
	}
	hook := func(n int, transition, adapter, action string, config map[string]any) map[string]any {
		return map[string]any{"id": fmt.Sprintf("ih_bo_%d", n), "transition_id": "trn_bo_" + transition, "event": "on_transition",
			"adapter_type": adapter, "action": action, "config": config}
	}
	// The job document tries to name the owner itself, from a field.
	build := map[string]any{"job": map[string]any{"owner": "user:{{field.requester}}", "owner_kind": "agent",
		"build":       map[string]any{"profile": "web", "repo": "app", "ref": sha},
		"output_sink": map[string]any{"type": "web-bundle", "target": "prj_1/app_1", "output_names": []string{"dist"}}}}
	expect(t, dev, http.StatusOK, "PATCH", "/v1/templates/"+tpl, map[string]any{
		"steps": []map[string]any{step("todo", 0), step("pr", 1), step("building", 2)},
		"transitions": []map[string]any{tr("start", "todo", "building"), tr("open", "todo", "pr"),
			tr("merge", "pr", "building"), tr("merge_close", "pr", "building"), tr("again", "building", "todo")},
		"integration_hooks": []map[string]any{
			hook(1, "start", "nexus", "submit_job", build),
			hook(2, "open", "combine", "publish_branch", nil), hook(3, "open", "github", "open_pr", nil),
			hook(4, "merge", "github", "merge_pr", nil), hook(5, "merge", "nexus", "submit_job", build),
			hook(6, "merge_close", "nexus", "submit_job", build),
		},
	}, nil)
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": tpl, "team_id": "team-eng", "name": "build-owner",
		"integration_configs": []map[string]any{
			{"adapter_type": "nexus", "config": map[string]any{"owner": "service-flow"}},
			{"adapter_type": "combine", "config": map[string]any{"repo": "acme/app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master", "auto_close_on_pr_merge": true}},
		},
		"rules": []map[string]any{{"key": "auto", "on": "item.created", "when": "has(item.fields.scheduled)",
			"do": []map[string]any{{"transition": map[string]any{"item": "source", "transition": "start"}}}}},
	}, &made)
	inst := made.ID
	repo.Branch(t, "feat/x", true)

	item := func() string {
		t.Helper()
		expect(t, dev, http.StatusCreated, "POST", "/v1/instances/"+inst+"/items", map[string]any{"title": "Build",
			"fields": map[string]any{"requester": "usr-mallory", "combine_branch": "feat/x"}}, &made)
		return made.ID
	}
	submitted := func(id string) (doc map[string]any) {
		nexus.with(func() {
			for _, d := range nexus.submitted {
				if strings.HasPrefix(d["id"].(string), "flow-"+id+"-") {
					doc = d
				}
			}
		})
		return doc
	}
	// audited says whether event was recorded since it last said so. The API
	// does not show payloads; a unit test checks the owner in them.
	seen := map[string]int{}
	audited := func(event string) bool {
		t.Helper()
		var out struct {
			Events []any `json:"events"`
		}
		expect(t, dev, http.StatusOK, "GET", "/v1/audit?workflow_id="+inst+"&event_type="+event, nil, &out)
		if len(out.Events) <= seen[event] {
			return false
		}
		seen[event] = len(out.Events)
		return true
	}
	type job struct {
		Owner string `json:"owner"`
		Kind  string `json:"owner_kind"`
	}
	owned := func(id, kind, principal string) {
		t.Helper()
		doc := submitted(id)
		if _, ok := doc["owner_kind"]; ok || doc["owner"] != kind+":"+principal {
			t.Fatalf("submitted job = %v, want owner %s:%s and no owner_kind", doc, kind, principal)
		}
		if !audited("nexus_job_submitted") {
			t.Error("no new nexus_job_submitted event")
		}
		var hist []struct {
			Kind      string `json:"principal_kind"`
			Principal string `json:"principal"`
		}
		// No client can change what was recorded.
		expect(t, dev, http.StatusOK, "PATCH", "/v1/items/"+id, map[string]any{"fields_patch": map[string]any{
			"principal": "usr-mallory", "principal_kind": "user", "owner": "usr-mallory", "nexus_job_owner": "user:usr-mallory"}}, nil)
		expect(t, dev, http.StatusOK, "GET", "/v1/items/"+id+"/history", nil, &hist)
		if h := hist[len(hist)-1]; h.Kind != kind || h.Principal != principal {
			t.Errorf("history = %+v", hist)
		}
		var res struct {
			Jobs []job `json:"nexus_jobs"`
		}
		expect(t, dev, http.StatusOK, "POST", "/v1/items/"+id+"/sync", nil, &res)
		if len(res.Jobs) != 1 || res.Jobs[0] != (job{principal, kind}) {
			t.Errorf("jobs = %+v", res.Jobs)
		}
		if _, fields := itemStepKey(t, dev, id); fields["nexus_job_owner"] != kind+":"+principal {
			t.Errorf("nexus_job_owner = %v", fields["nexus_job_owner"])
		}
	}
	refused := func(id string) {
		t.Helper()
		var fields map[string]any
		eventually(t, "the refusal of "+id, func() bool {
			_, fields = itemStepKey(t, dev, id)
			return fields["last_hook_error"] != nil
		})
		if e, _ := fields["last_hook_error"].(string); !strings.Contains(e, "needs a person or agent as its owner") {
			t.Errorf("last_hook_error = %q", e)
		}
		// Flow records the event after the error on the item, and a schedule's
		// item is refused in the background: the error can show up first.
		eventually(t, "the nexus_job_submit_failed event of "+id, func() bool { return audited("nexus_job_submit_failed") })
		// Sync does not submit it either.
		expect(t, dev, http.StatusOK, "POST", "/v1/items/"+id+"/sync", nil, nil)
		if doc := submitted(id); doc != nil {
			t.Errorf("submitted %v", doc)
		}
	}

	t.Run("a person's trigger", func(t *testing.T) {
		id := item()
		moveItem(t, dev, id, "trn_bo_start")
		owned(id, "user", "usr-dev")
	})
	t.Run("an agent's trigger", func(t *testing.T) {
		id := item()
		moveItem(t, builder, id, "trn_bo_start")
		owned(id, "agent", "agt-builder")
	})
	t.Run("a merge through Flow", func(t *testing.T) {
		id := item()
		moveItem(t, dev, id, "trn_bo_open")
		expect(t, lead, http.StatusOK, "POST", "/v1/items/"+id+"/approve", map[string]any{"commit": sha}, nil)
		moveItem(t, lead, id, "trn_bo_merge")
		owned(id, "user", "usr-lead")
	})
	t.Run("a merge outside Flow", func(t *testing.T) {
		id := item()
		moveItem(t, dev, id, "trn_bo_open")
		expect(t, lead, http.StatusOK, "POST", "/v1/items/"+id+"/approve", map[string]any{"commit": sha}, nil)
		mu.Lock()
		mergedPulls[pulls] = true
		mu.Unlock()
		expect(t, lead, http.StatusOK, "POST", "/v1/items/"+id+"/sync", nil, nil)
		refused(id)
	})
	t.Run("a schedule", func(t *testing.T) {
		expect(t, dev, http.StatusCreated, "POST", "/v1/schedules", map[string]any{"name": "nightly", "interval": "1s", "instance_id": inst, "prompt": "x",
			"work_item": map[string]any{"title": "Nightly", "skip_if_open": true, "fields": map[string]any{"scheduled": "yes", "requester": "usr-dev"}}}, nil)
		var id string
		eventually(t, "the scheduled item", func() bool {
			var items []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			}
			expect(t, dev, http.StatusOK, "GET", "/v1/instances/"+inst+"/items", nil, &items)
			for _, w := range items {
				if w.Title == "Nightly" {
					id = w.ID
				}
			}
			return id != ""
		})
		refused(id)
	})
}
