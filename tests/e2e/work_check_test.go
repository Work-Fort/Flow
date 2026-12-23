// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWorkCheck_HandIn drives the hand-in check of dual-forge-sdlc against a
// real Git repository: refusals leave the item and its worker alone, pushing a
// commit lets it through, and only someone other than the worker can override.
func TestWorkCheck_HandIn(t *testing.T) {
	nexus := &workerNexus{}
	nexusSrv := httptest.NewServer(nexus)
	t.Cleanup(nexusSrv.Close)
	repo := harness.NewGitRepo(t, "app")
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+nexusSrv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	lead := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "app-lead", "Lead", "user"))
	worker := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "app-dev", "Worker", "user"))

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := lead.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "check",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "github", "config": map[string]any{"repo": "acme/app", "default_base": "master"}},
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": "app-dev"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	start := func(vms int) string {
		t.Helper()
		var item struct {
			ID string `json:"id"`
		}
		if status, body, err := lead.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "w"}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		moveItem(t, lead, item.ID, "trn_df_start")
		eventually(t, "spawn", func() bool { return nexus.get(func() int { return nexus.vmsCreated }) == vms })
		return item.ID
	}
	// handIn requests review with extra body fields and returns status and body.
	handIn := func(c *harness.Client, id string, extra map[string]any) (int, string) {
		t.Helper()
		req := map[string]any{"transition_id": "trn_df_review"}
		for k, v := range extra {
			req[k] = v
		}
		status, body, err := c.PostJSON("/v1/items/"+id+"/transition", req, nil)
		if err != nil && status == 0 {
			t.Fatal(err)
		}
		return status, string(body)
	}
	refused := func(id string, gotStatus int, body string, wantStatus int, wantText string) {
		t.Helper()
		if gotStatus != wantStatus || !strings.Contains(body, wantText) {
			t.Fatalf("status=%d body=%s, want %d mentioning %q", gotStatus, body, wantStatus, wantText)
		}
		var got struct {
			CurrentStepID string `json:"current_step_id"`
		}
		if status, b, err := lead.GetJSON("/v1/items/"+id, &got); err != nil || status != http.StatusOK {
			t.Fatalf("get item: status=%d body=%s err=%v", status, b, err)
		}
		if got.CurrentStepID != "stp_df_in_progress" {
			t.Fatalf("refused item moved to %s", got.CurrentStepID)
		}
	}

	id := start(1)
	status, body := handIn(worker, id, nil)
	refused(id, status, body, http.StatusUnprocessableEntity, "combine_branch is not set")

	if status, b, err := worker.PatchJSON("/v1/items/"+id, map[string]any{"fields_patch": map[string]any{"combine_branch": "feat/w"}}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("set branch: status=%d body=%s err=%v", status, b, err)
	}
	status, body = handIn(worker, id, nil)
	refused(id, status, body, http.StatusUnprocessableEntity, "does not exist")

	repo.Branch(t, "feat/w", false)
	status, body = handIn(worker, id, nil)
	refused(id, status, body, http.StatusUnprocessableEntity, "no commits beyond")

	status, body = handIn(worker, id, map[string]any{"override_work_check": true, "reason": "done", "actor_agent_id": "app-lead"})
	refused(id, status, body, http.StatusForbidden, "own worker")
	status, body = handIn(lead, id, map[string]any{"override_work_check": true})
	refused(id, status, body, http.StatusBadRequest, "requires a reason")

	time.Sleep(200 * time.Millisecond) // teardown is asynchronous
	if n := nexus.get(func() int { return nexus.workDeleted }); n != 0 {
		t.Fatalf("a refused hand-in deleted the worker's drive")
	}

	repo.Branch(t, "feat/w", true)
	if status, body = handIn(worker, id, nil); status != http.StatusOK {
		t.Fatalf("hand-in with commits: status=%d body=%s", status, body)
	}
	eventually(t, "teardown", func() bool { return nexus.get(func() int { return nexus.workDeleted }) == 1 })

	// The Lead parks an item that never had any work.
	parked := start(2)
	if status, body = handIn(lead, parked, map[string]any{"override_work_check": true, "reason": "parked"}); status != http.StatusOK {
		t.Fatalf("override: status=%d body=%s", status, body)
	}
	var audit struct {
		Events []struct {
			Type    string `json:"type"`
			AgentID string `json:"agent_id"`
		} `json:"events"`
	}
	if status, b, err := lead.GetJSON("/v1/audit?workflow_id="+inst.ID+"&event_type=work_check_overridden", &audit); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, b, err)
	}
	if len(audit.Events) != 1 || audit.Events[0].AgentID != "app-lead" {
		t.Fatalf("audit = %+v", audit.Events)
	}

	// With Combine gone, nothing gets through.
	down := start(3)
	if status, b, err := worker.PatchJSON("/v1/items/"+down, map[string]any{"fields_patch": map[string]any{"combine_branch": "feat/w"}}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("set branch: status=%d body=%s err=%v", status, b, err)
	}
	combine.Close()
	status, body = handIn(worker, down, nil)
	refused(down, status, body, http.StatusBadGateway, "try again")
}

// TestWorkCheck_SentBack: after a rejection the same tip is refused, for a
// worker that also rewrites the item's fields, and any other tip passes.
func TestWorkCheck_SentBack(t *testing.T) {
	repo := harness.NewGitRepo(t, "app")
	var down atomic.Bool
	git := repo.Handler(t)
	combine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		git.ServeHTTP(w, r)
	}))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-lead", "app-lead", "Lead", "user"))

	post := func(path string, req map[string]any, want int) string {
		t.Helper()
		status, body, err := c.PostJSON(path, req, nil)
		if status != want {
			t.Fatalf("POST %s: status=%d body=%s err=%v, want %d", path, status, body, err, want)
		}
		return string(body)
	}
	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "rework",
		"integration_configs": []map[string]any{{"adapter_type": "combine", "config": map[string]any{"repo": "app"}}},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	fields := map[string]any{"combine_branch": "feat/r", "base_branch": "master"}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "r", "fields": fields}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	handIn := func(want int) string {
		t.Helper()
		return post("/v1/items/"+item.ID+"/transition", map[string]any{"transition_id": "trn_df_review"}, want)
	}
	reject := func() {
		t.Helper()
		moveItem(t, c, item.ID, "trn_df_gate")
		post("/v1/items/"+item.ID+"/reject", map[string]any{"agent_id": "app-lead", "comment": "rework"}, http.StatusOK)
	}
	refused := func(tip string) {
		t.Helper()
		if body := handIn(http.StatusUnprocessableEntity); !strings.Contains(body, tip) || !strings.Contains(body, "sent back") {
			t.Fatalf("refusal %s does not name the sent-back commit %s", body, tip)
		}
	}

	moveItem(t, c, item.ID, "trn_df_start")
	first := repo.Commit(t, "feat/r", "master", "first")
	handIn(http.StatusOK)
	reject()
	refused(first)
	if status, body, err := c.PatchJSON("/v1/items/"+item.ID, map[string]any{"fields": fields}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("replace fields: status=%d body=%s err=%v", status, body, err)
	}
	refused(first)

	second := repo.Commit(t, "feat/r", first, "second")
	handIn(http.StatusOK)
	reject()
	refused(second)

	repo.Commit(t, "feat/r", "master", "rebased") // force-push
	handIn(http.StatusOK)

	// Combine is down during the rejection: it goes through, and the next
	// hand-in only gets the check against the base branch.
	down.Store(true)
	reject()
	down.Store(false)
	handIn(http.StatusOK)
}
