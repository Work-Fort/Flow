// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"encoding/json"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestGateSubject_BuildToApproval builds a bundle, enters the gate and approves
// exactly what was saved, over HTTP. Another release goes live first, so the
// first approval is stale; the second one goes live in Combine.
func TestGateSubject_BuildToApproval(t *testing.T) {
	sha, digest := strings.Repeat("a", 40), strings.Repeat("d", 64)
	var job string
	var revision atomic.Int64
	var promoted atomic.Value
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/bundles/builds/prj_1/app_1", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"builds": []any{map[string]any{"receipt": map[string]any{
			"project_id": "prj_1", "app_id": "app_1", "source_sha": sha, "job_id": job, "digest": digest}}}})
	})
	mux.HandleFunc("GET /api/v1/bundles/promotions/prj_1/app_1/live", func(w http.ResponseWriter, _ *http.Request) {
		if rev := revision.Load(); rev > 0 {
			_ = json.NewEncoder(w).Encode(map[string]any{"project_id": "prj_1", "app_id": "app_1", "channel": "live", "revision": strconv.FormatInt(rev, 10)})
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_promoted","message":"never promoted"}`))
	})
	mux.HandleFunc("POST /api/v1/bundles/promotions", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Target map[string]string `json:"target"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Target["expected_prior_revision"] != strconv.FormatInt(revision.Load(), 10) {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"stale_revision","message":"the channel moved on"}`))
			return
		}
		promoted.Store(req.Target)
		answer := map[string]any{"revision": strconv.FormatInt(revision.Add(1), 10)}
		for _, k := range []string{"project_id", "app_id", "channel", "source_sha", "digest"} {
			answer[k] = req.Target[k]
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"promotion": answer})
	})
	combine := httptest.NewServer(mux)
	t.Cleanup(combine.Close)
	_, nexusURL := newNexusJobsFake(t)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--combine-url", combine.URL,
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	must := func(want int) func(int, []byte, error) {
		return func(status int, body []byte, err error) {
			t.Helper()
			if err != nil || status != want {
				t.Fatalf("status %d, want %d: %s %v", status, want, body, err)
			}
		}
	}
	var made struct {
		ID string `json:"id"`
	}
	must(http.StatusCreated)(c.PostJSON("/v1/templates", map[string]any{"name": "gate-subject"}, &made))
	tpl := made.ID
	p := func(id string) string { return id + "_" + tpl }
	promote := func(transition string) map[string]any {
		return map[string]any{"id": p("promote"), "transition_id": transition, "adapter_type": "combine", "action": "promote_release"}
	}
	must(http.StatusUnprocessableEntity)(c.PatchJSON("/v1/templates/"+tpl, map[string]any{"integration_hooks": []map[string]any{promote(p("ready"))}}, nil))
	must(http.StatusOK)(c.PatchJSON("/v1/templates/"+tpl, map[string]any{
		"steps": []map[string]any{
			{"id": p("dev"), "key": "dev", "name": "Dev", "type": "task", "position": 0},
			{"id": p("build"), "key": "build", "name": "Build", "type": "task", "position": 1},
			{"id": p("gate"), "key": "gate", "name": "Release", "type": "gate", "position": 2, "approval": map[string]any{
				"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": p("dev"),
				"subject": map[string]any{"kind": "web-bundle-release", "params": map[string]any{"project_id": "prj_1", "app_id": "{{field.app}}", "channel": "live"}}}},
			{"id": p("done"), "key": "done", "name": "Done", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": p("start"), "key": "start", "name": "Build", "from_step_id": p("dev"), "to_step_id": p("build")},
			{"id": p("ready"), "key": "ready", "name": "Ready", "from_step_id": p("build"), "to_step_id": p("gate")},
			{"id": p("pass"), "key": "pass", "name": "Pass", "from_step_id": p("gate"), "to_step_id": p("done")},
		},
		"integration_hooks": []map[string]any{{"id": p("hook"), "transition_id": p("start"), "event": "transition", "adapter_type": "nexus", "action": "submit_job",
			"config": map[string]any{"job": map[string]any{"owner": "agent:builder", "build": map[string]any{"profile": "web", "repo": "app", "ref": "{{field.published_commit}}"},
				"output_sink": map[string]any{"type": "web-bundle", "target": "prj_1/{{field.app}}", "output_names": []string{"dist"}}}}}, promote(p("pass"))},
	}, nil))
	must(http.StatusCreated)(c.PostJSON("/v1/instances", map[string]any{"template_id": tpl, "team_id": "team-eng", "name": "gate-subject"}, &made))
	must(http.StatusCreated)(c.PostJSON("/v1/instances/"+made.ID+"/items", map[string]any{"title": "Release", "fields": map[string]any{"app": "app_1", "published_commit": sha}}, &made))
	item := made.ID
	job = "flow-" + item + "-1"
	moveItem(t, c, item, p("start"))

	status, body, err := c.PostJSON("/v1/items/"+item+"/transition", map[string]any{"transition_id": p("ready")}, nil)
	if err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "not done") {
		t.Fatalf("gate without a finished build: %d %s %v", status, body, err)
	}
	for i, ev := range []struct {
		typ  string
		data map[string]any
	}{
		{"job.artifacts_ready", map[string]any{"job_id": job, "state": "collecting", "commit": sha}},
		{"job.finished", map[string]any{"job_id": job, "state": "done",
			"sink_receipt": map[string]any{"type": "web-bundle", "ref": "prj_1/app_1@" + sha, "digest": digest}}},
	} {
		if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, "msg_flow_00000000010"+string(rune('0'+i)), ev.typ, ev.data); status != http.StatusNoContent {
			t.Fatalf("%s: %d", ev.typ, status)
		}
	}
	moveItem(t, c, item, p("ready"))
	must(http.StatusOK)(c.PatchJSON("/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"app": "app_2"}}, nil))

	var gate struct {
		CanApprove bool `json:"can_approve"`
		Subject    struct {
			Kind    string              `json:"kind"`
			Ref     string              `json:"ref"`
			Digest  string              `json:"digest"`
			Details []map[string]string `json:"details"`
		} `json:"subject"`
	}
	must(http.StatusOK)(c.GetJSON("/v1/items/"+item+"/gate", &gate))
	if s := gate.Subject; !gate.CanApprove || s.Kind != "web-bundle-release" || s.Ref != sha || s.Digest == "" ||
		len(s.Details) != 4 || s.Details[0]["value"] != "prj_1 / app_1" || s.Details[3]["value"] != "0" {
		t.Fatalf("gate = %+v", gate)
	}
	// Scope's query for the releases of one app. The item's fields already name
	// another app: what was saved at the gate counts.
	releases := func(app string) []map[string]any {
		t.Helper()
		var res struct {
			Items []map[string]any `json:"items"`
			Total int              `json:"total"`
		}
		must(http.StatusOK)(c.GetJSON("/v1/items?subject_kind=web-bundle-release&subject_action=project_id:prj_1&subject_action=app_id:"+app+"&include=subject", &res))
		if res.Total != len(res.Items) {
			t.Fatalf("releases of %s = %+v", app, res)
		}
		return res.Items
	}
	if got := releases("app_1"); len(got) != 1 || got[0]["id"] != item {
		t.Fatalf("releases of app_1 = %v", got)
	} else if s, _ := got[0]["subject"].(map[string]any); s["digest"] != gate.Subject.Digest || s["ref"] != sha || s["kind"] != gate.Subject.Kind {
		t.Fatalf("subject in the search = %v, at the gate %+v", s, gate.Subject)
	}
	if got := releases("app_2"); len(got) != 0 {
		t.Fatalf("releases of app_2 = %v", got)
	}
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{}, nil))
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest}, nil))
	// Another release goes live first. The item enters the gate again, from the
	// item's fields as they are now.
	revision.Store(3)
	must(http.StatusOK)(c.PatchJSON("/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"app": "app_1"}}, nil))
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": gate.Subject.Digest}, nil))
	if step, _ := itemStepKey(t, c, item); step != "gate" || promoted.Load() != nil {
		t.Fatalf("after a stale approval: at %s, promoted %v", step, promoted.Load())
	}
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": gate.Subject.Digest}, nil))
	must(http.StatusOK)(c.GetJSON("/v1/items/"+item+"/gate", &gate))
	if gate.Subject.Details[3]["value"] != "3" {
		t.Fatalf("gate after a stale approval = %+v", gate)
	}
	must(http.StatusOK)(c.PatchJSON("/v1/items/"+item, map[string]any{"fields_patch": map[string]any{"app": "app_2"}}, nil))
	must(http.StatusOK)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": gate.Subject.Digest}, nil))
	if got, _ := promoted.Load().(map[string]string); got["app_id"] != "app_1" || got["source_sha"] != sha || got["digest"] != digest || got["channel"] != "live" || revision.Load() != 4 {
		t.Fatalf("promoted %v, revision %d", got, revision.Load())
	}
	if step, _ := itemStepKey(t, c, item); step != "done" {
		t.Fatalf("item is at %s", step)
	}
	if got := releases("app_1"); len(got) != 0 {
		t.Fatalf("releases after the approval = %v", got)
	}
	var approvals []map[string]any
	must(http.StatusOK)(c.GetJSON("/v1/items/"+item+"/approvals", &approvals))
	if len(approvals) != 2 || approvals[1]["subject_digest"] != gate.Subject.Digest || approvals[1]["approver_kind"] != "user" || approvals[1]["approver_principal"] != "usr-dev" {
		t.Fatalf("approvals = %v", approvals)
	}
}
