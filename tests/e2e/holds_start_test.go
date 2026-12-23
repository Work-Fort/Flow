// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestHolds_WorkerStartWaitsForRelease holds a worker before its item enters
// the worker step: Flow starts nothing, inspect and the worker list show it as
// held, the item stays in its step, and the release lets the start through.
func TestHolds_WorkerStartWaitsForRelease(t *testing.T) {
	nexus := newStatefulNexus("")
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}

	var h holdBody
	if status, body, err := c.PostJSON("/v1/holds", map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "e2e"}, &h); err != nil || status != http.StatusCreated {
		t.Fatalf("create hold: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")

	workerState := func() string {
		var w struct {
			State string `json:"state"`
		}
		if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w.State
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	waitFor("held state", func() bool { return workerState() == "held" })
	time.Sleep(300 * time.Millisecond) // give a wrong start a chance to show
	if _, _, created := nexus.snapshot(); created != 0 {
		t.Fatalf("Flow created %d VMs for a held worker", created)
	}
	var list []struct {
		WorkItemID string `json:"work_item_id"`
		State      string `json:"state"`
	}
	if status, body, err := c.GetJSON("/v1/workers", &list); err != nil || status != http.StatusOK {
		t.Fatalf("list workers: status=%d body=%s err=%v", status, body, err)
	}
	found := false
	for _, w := range list {
		found = found || (w.WorkItemID == item.ID && w.State == "held")
	}
	if !found {
		t.Fatalf("workers list = %+v, want %s held", list, item.ID)
	}
	var got struct {
		CurrentStepID string `json:"current_step_id"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+item.ID, &got); err != nil || status != http.StatusOK || got.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("item: status=%d body=%s err=%v step=%s", status, body, err, got.CurrentStepID)
	}
	// A restart is refused while held.
	if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/worker/restart", map[string]any{}, nil); err != nil || status < 400 {
		t.Fatalf("restart while held: status=%d body=%s err=%v", status, body, err)
	}

	if status, body, err := c.PostJSON("/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("release: status=%d body=%s err=%v", status, body, err)
	}
	waitFor("the start after the release", func() bool { _, _, created := nexus.snapshot(); return created == 1 })
	waitFor("running state", func() bool { return workerState() != "held" })
}
