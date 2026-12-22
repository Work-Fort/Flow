// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"encoding/json"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestGateSubject_BuildToApproval builds a bundle, enters the gate and approves
// exactly what was saved, over HTTP.
func TestGateSubject_BuildToApproval(t *testing.T) {
	sha, digest := strings.Repeat("a", 40), strings.Repeat("d", 64)
	var job string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/bundles/builds/prj_1/app_1", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"builds": []any{map[string]any{"receipt": map[string]any{
			"project_id": "prj_1", "app_id": "app_1", "source_sha": sha, "job_id": job, "digest": digest}}}})
	})
	mux.HandleFunc("GET /api/v1/bundles/promotions/prj_1/app_1/live", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_promoted","message":"never promoted"}`))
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
				"output_sink": map[string]any{"type": "web-bundle", "target": "prj_1/{{field.app}}", "output_names": []string{"dist"}}}}}},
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
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{}, nil))
	must(http.StatusConflict)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": digest}, nil))
	must(http.StatusOK)(c.PostJSON("/v1/items/"+item+"/approve", map[string]any{"subject_digest": gate.Subject.Digest}, nil))
	if step, _ := itemStepKey(t, c, item); step != "done" {
		t.Fatalf("item is at %s", step)
	}
	var approvals []map[string]any
	must(http.StatusOK)(c.GetJSON("/v1/items/"+item+"/approvals", &approvals))
	if len(approvals) != 1 || approvals[0]["subject_digest"] != gate.Subject.Digest || approvals[0]["approver_kind"] != "user" || approvals[0]["approver_principal"] != "usr-dev" {
		t.Fatalf("approvals = %v", approvals)
	}
}
