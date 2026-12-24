// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// configApplyPolicy gives "dev" the normal write capabilities and "ops" the
// same plus policy:operate, the admin capability hand edits of objects
// deployed from config files need.
const configApplyPolicy = `{
	"groups": {"writers": ["dev", "ops"]},
	"flow": [
		{"project": "*", "principals": ["group:writers"], "capabilities": [
			"project:read", "project:write", "template:read", "template:write", "instance:read", "instance:write",
			"vocabulary:read", "vocabulary:write", "work_item:read", "work_item:write"]},
		{"project": "*", "principals": ["ops"], "capabilities": ["policy:operate"]}
	]
}`

const configApplyFile = `
vocabularies:
  - key: cfg-ops
    name: Config Ops
    release_event: shipped
    events:
      - event_type: shipped
        message_template: "{{.Tag}} shipped"
templates:
  - key: cfg-apply
    name: Config Apply
    description: Deployed from files
    ui_config: {board: {columns: 3}}
    steps:
      - {key: todo, name: To Do, type: task, position: 0}
      - key: review
        name: Review
        type: gate
        position: 1
        approval: {mode: any, required_approvers: 1, approver_role_id: role-reviewer, rejection_step: todo}
      - {key: done, name: Done, type: task, position: 2}
    transitions:
      - {key: submit, name: Submit, from: todo, to: review}
      - {key: approve, name: Approve, from: review, to: done}
    integration_hooks:
      - {transition: approve, adapter_type: sharkfin, action: post, config: {channel: cfg}}
projects:
  - key: cfg-apply-prj
    name: Config Apply Project
    channel_name: "#cfg-apply"
    template: cfg-apply
    vocabulary: cfg-ops
instances:
  - key: cfg-apply-queue
    name: Config Apply Queue
    template: cfg-apply
    project: cfg-apply-prj
    team_id: team-cfg
    integration_configs:
      - {adapter_type: combine, config: {repo: cfg}}
  - key: cfg-apply-spare
    name: Config Apply Spare
    template: cfg-apply
    team_id: team-cfg
`

// TestConfigAsCode_Apply runs the apply cycle: apply from scratch, plan is
// empty, a hand edit of a deployed object needs policy:operate and shows as
// drift, apply converges back, deletes need --allow-deletes, and a step
// holding a work item is never removed.
func TestConfigAsCode_Apply(t *testing.T) {
	dir := t.TempDir()
	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(configApplyPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(polPath))
	defer env.Cleanup(t)
	opsToken := env.JWKS.SignJWTWithGroups("id-ops", "ops", "Ops", nil)
	ops := harness.NewClient(env.Daemon.BaseURL(), opsToken)
	dev := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-dev", "dev", "Dev", nil))

	run := func(token, stdin string, wantCode int, args ...string) string {
		t.Helper()
		cmd := exec.Command(env.Daemon.Binary(), args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+env.Daemon.BaseURL(), "FLOW_TOKEN="+token,
			"XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		code := 0
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else if err != nil {
			t.Fatalf("flow %v: %v", args, err)
		}
		if code != wantCode {
			t.Fatalf("flow %v: exit %d, want %d; output:\n%s", args, code, wantCode, out)
		}
		return string(out)
	}

	// The live baseline (seeded vocabularies) plus the declared objects.
	basePath := filepath.Join(dir, "base.yaml")
	run(opsToken, "", 0, "config", "export", "--skip-policy", "--out", basePath)
	appPath := filepath.Join(dir, "app.yaml")
	writeApp := func(content string) {
		t.Helper()
		if err := os.WriteFile(appPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeApp(configApplyFile)
	files := []string{"-f", basePath, "-f", appPath}
	plan := func(wantCode int) string {
		t.Helper()
		return run(opsToken, "", wantCode, append([]string{"config", "plan", "--detailed-exitcode", "--color", "never"}, files...)...)
	}
	apply := func(token string, wantCode int, extra ...string) string {
		t.Helper()
		args := append([]string{"config", "apply", "--color", "never"}, files...)
		return run(token, "", wantCode, append(args, extra...)...)
	}

	// Nothing is written without confirmation, nor by someone without
	// policy:operate.
	out := run(opsToken, "no\n", 1, append([]string{"config", "apply", "--color", "never"}, files...)...)
	if !strings.Contains(out, "apply cancelled") {
		t.Errorf("unconfirmed apply: %s", out)
	}
	devToken := env.JWKS.SignJWTWithGroups("id-dev", "dev", "Dev", nil)
	out = run(devToken, "", 1, append([]string{"config", "apply", "--yes", "--color", "never"}, files...)...)
	if !strings.Contains(out, "403") || !strings.Contains(out, "policy:operate") {
		t.Errorf("apply by dev: %s", out)
	}
	expect(t, ops, http.StatusNotFound, "GET", "/v1/templates/cfg-apply", nil, nil)

	// Apply from scratch, then the plan is empty.
	out = apply(opsToken, 0, "--yes")
	for _, want := range []string{`applied: create template "cfg-apply"`, `applied: create instance "cfg-apply-queue"`, "Apply complete"} {
		if !strings.Contains(out, want) {
			t.Errorf("apply output lacks %q:\n%s", want, out)
		}
	}
	if out := plan(0); !strings.Contains(out, "No changes") {
		t.Errorf("plan after apply: %s", out)
	}
	var tpl struct {
		Steps []struct {
			ID  string `json:"id"`
			Key string `json:"key"`
		} `json:"steps"`
	}
	expect(t, ops, http.StatusOK, "GET", "/v1/templates/cfg-apply", nil, &tpl)
	stepIDs := map[string]string{}
	for _, s := range tpl.Steps {
		stepIDs[s.Key] = s.ID
	}

	// Hand edits of deployed objects need policy:operate.
	expect(t, dev, http.StatusForbidden, "PATCH", "/v1/templates/cfg-apply", map[string]any{"name": "Dev Edit"}, nil)
	expect(t, dev, http.StatusForbidden, "PATCH", "/v1/projects/cfg-apply-prj", map[string]any{"description": "dev"}, nil)
	expect(t, dev, http.StatusForbidden, "PATCH", "/v1/instances/cfg-apply-queue", map[string]any{"name": "dev"}, nil)
	expect(t, dev, http.StatusForbidden, "PATCH", "/v1/vocabularies/cfg-ops", map[string]any{"description": "dev"}, nil)
	expect(t, dev, http.StatusForbidden, "DELETE", "/v1/instances/cfg-apply-spare", nil, nil)
	// Hand-made objects stay editable by writers.
	expect(t, dev, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "Dev Own", "key": "dev-own"}, nil)
	expect(t, dev, http.StatusOK, "PATCH", "/v1/templates/dev-own", map[string]any{"description": "mine"}, nil)
	expect(t, dev, http.StatusNoContent, "DELETE", "/v1/templates/dev-own", nil, nil)

	// An admin's hand edit works and shows as drift.
	expect(t, ops, http.StatusOK, "PATCH", "/v1/templates/cfg-apply", map[string]any{"name": "Hand Edited"}, nil)
	expect(t, ops, http.StatusOK, "PATCH", "/v1/instances/cfg-apply-queue", map[string]any{"status": "paused"}, nil)
	out = plan(2)
	if !strings.Contains(out, `~ update template "cfg-apply"`) || !strings.Contains(out, `name: "Hand Edited" -> "Config Apply"`) ||
		!strings.Contains(out, `~ update instance "cfg-apply-queue"`) {
		t.Errorf("drift plan:\n%s", out)
	}
	// Apply converges back.
	apply(opsToken, 0, "--yes")
	if out := plan(0); !strings.Contains(out, "No changes") {
		t.Errorf("plan after converging: %s", out)
	}
	expect(t, ops, http.StatusOK, "GET", "/v1/templates/cfg-apply", nil, &tpl)
	for _, s := range tpl.Steps {
		if stepIDs[s.Key] != s.ID {
			t.Errorf("step %s changed ID: %s -> %s", s.Key, stepIDs[s.Key], s.ID)
		}
	}

	// Two runtime configs are refused before anything is written.
	writeApp(strings.Replace(configApplyFile, "      - {adapter_type: combine, config: {repo: cfg}}\n",
		"      - {adapter_type: runtime, config: {}}\n      - {adapter_type: runtime, config: {keep_resources_in_scope: false}}\n", 1))
	if out := apply(opsToken, 1, "--yes"); !strings.Contains(out, "only one runtime config") || strings.Contains(out, "applied:") {
		t.Errorf("two runtime configs: %s", out)
	}

	// A delete is refused by default and done with --allow-deletes.
	writeApp(strings.Replace(configApplyFile, `  - key: cfg-apply-spare
    name: Config Apply Spare
    template: cfg-apply
    team_id: team-cfg
`, "", 1))
	out = apply(opsToken, 1, "--yes")
	if !strings.Contains(out, `delete instance "cfg-apply-spare": deletes need --allow-deletes`) {
		t.Errorf("refused delete: %s", out)
	}
	expect(t, ops, http.StatusOK, "GET", "/v1/instances/cfg-apply-spare", nil, nil)
	apply(opsToken, 0, "--yes", "--allow-deletes")
	expect(t, ops, http.StatusNotFound, "GET", "/v1/instances/cfg-apply-spare", nil, nil)
	plan(0)

	// A work item at "todo": dropping that step is refused, by apply even
	// with --allow-destructive and by the server, and so is deleting the
	// instance that holds the item.
	var item struct {
		ID            string `json:"id"`
		CurrentStepID string `json:"current_step_id"`
	}
	expect(t, ops, http.StatusCreated, "POST", "/v1/instances/cfg-apply-queue/items", map[string]any{"title": "Held"}, &item)
	if item.CurrentStepID != stepIDs["todo"] {
		t.Fatalf("item at %s, want %s", item.CurrentStepID, stepIDs["todo"])
	}
	dropped := strings.NewReplacer(
		"      - {key: todo, name: To Do, type: task, position: 0}\n", "",
		", rejection_step: todo", "",
		"      - {key: submit, name: Submit, from: todo, to: review}\n", "",
	).Replace(configApplyFile)
	writeApp(strings.Replace(dropped, `  - key: cfg-apply-spare
    name: Config Apply Spare
    template: cfg-apply
    team_id: team-cfg
`, "", 1))
	out = apply(opsToken, 1, "--yes", "--allow-destructive")
	if !strings.Contains(out, `step "todo" holds 1 work item(s) in instance "cfg-apply-queue"`) {
		t.Errorf("drop of a held step: %s", out)
	}
	expect(t, ops, http.StatusConflict, "PATCH", "/v1/templates/cfg-apply", map[string]any{
		"steps": []map[string]any{
			{"id": stepIDs["review"], "key": "review", "name": "Review", "type": "gate", "position": 1,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "role-reviewer"}},
			{"id": stepIDs["done"], "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions":       []map[string]any{},
		"integration_hooks": []map[string]any{}, // the live one is on a transition dropped here
	}, nil)
	expect(t, ops, http.StatusConflict, "DELETE", "/v1/instances/cfg-apply-queue", nil, nil)
	var after struct {
		CurrentStepID string `json:"current_step_id"`
	}
	expect(t, ops, http.StatusOK, "GET", "/v1/items/"+item.ID, nil, &after)
	if after.CurrentStepID != stepIDs["todo"] {
		t.Errorf("item moved to %s", after.CurrentStepID)
	}
	// The template is unchanged: the refusal came before any write.
	writeApp(strings.Replace(configApplyFile, `  - key: cfg-apply-spare
    name: Config Apply Spare
    template: cfg-apply
    team_id: team-cfg
`, "", 1))
	if out := plan(0); !strings.Contains(out, "No changes") {
		t.Errorf("plan after refusals: %s", out)
	}
}
