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

// TestConfigAsCode_ExportPlanRoundTrip builds some configuration through the
// REST API, exports it with "flow config export", and checks that "flow
// config plan" of the export shows no changes, that an edited file shows
// exactly the edit, and that neither command changes anything.
func TestConfigAsCode_ExportPlanRoundTrip(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	token := env.Daemon.SignJWT("svc-config", "flow-config", "Flow Config", "service")
	c := harness.NewClient(env.Daemon.BaseURL(), token)

	var tpl keyedObject
	if status, body, err := c.PostJSON("/v1/templates", map[string]any{
		"name": "Config Feature", "key": "cfg-feature", "ui_config": map[string]any{"board": map[string]any{"columns": 3}},
	}, &tpl); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: status=%d err=%v body=%s", status, err, body)
	}
	if status, body, err := c.PatchJSON("/v1/templates/cfg-feature", map[string]any{
		"steps": []map[string]any{
			{"id": "stp_cfg_todo", "key": "todo", "name": "To Do", "type": "task", "position": 0},
			{"id": "stp_cfg_review", "key": "review", "name": "Review", "type": "gate", "position": 1,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "role-reviewer", "rejection_step_id": "stp_cfg_todo"}},
			{"id": "stp_cfg_done", "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions": []map[string]any{
			{"id": "trn_cfg_submit", "key": "submit", "name": "Submit", "from_step_id": "stp_cfg_todo", "to_step_id": "stp_cfg_review", "guard": "true"},
			{"id": "trn_cfg_approve", "key": "approve", "name": "Approve", "from_step_id": "stp_cfg_review", "to_step_id": "stp_cfg_done"},
		},
		"integration_hooks": []map[string]any{
			{"transition_id": "trn_cfg_approve", "adapter_type": "sharkfin", "action": "post", "config": map[string]any{"channel": "cfg"}},
		},
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("patch template: status=%d err=%v body=%s", status, err, body)
	}
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{
		"name": "Config Project", "key": "cfg-project", "channel_name": "#cfg", "template_id": "cfg-feature", "vocabulary_id": "sdlc",
	}, nil); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: status=%d err=%v body=%s", status, err, body)
	}
	for _, in := range []map[string]any{
		{"name": "Config Queue", "key": "cfg-queue", "template_id": "cfg-feature", "project_id": "cfg-project", "team_id": "team-cfg",
			"integration_configs": []map[string]any{{"adapter_type": "combine", "config": map[string]any{"repo": "cfg"}}}},
		{"name": "Config Access", "key": "cfg-access", "template_id": "access-request", "team_id": "team-cfg"},
	} {
		if status, body, err := c.PostJSON("/v1/instances", in, nil); err != nil || status != http.StatusCreated {
			t.Fatalf("create instance: status=%d err=%v body=%s", status, err, body)
		}
	}

	var before map[string]any
	if status, _, err := c.GetJSON("/v1/templates/cfg-feature", &before); err != nil || status != http.StatusOK {
		t.Fatalf("get template: status=%d err=%v", status, err)
	}

	dir := t.TempDir()
	run := func(wantCode int, args ...string) string {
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

	yamlPath := filepath.Join(dir, "export", "flow.yaml")
	run(0, "config", "export", "--out", yamlPath)
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		t.Fatal(err)
	}
	exported := string(data)
	for _, want := range []string{"key: cfg-feature", "rejection_step: todo", "from: review", "transition: approve",
		"template: cfg-feature", "vocabulary: sdlc", "project: cfg-project", "template: access-request", "repo: cfg"} {
		if !strings.Contains(exported, want) {
			t.Errorf("export lacks %q:\n%s", want, exported)
		}
	}
	for _, leak := range []string{"tpl_", "stp_", "trn_", "prj_", "ins_", "created_at", "key: access-request", "key: dual-forge-sdlc"} {
		if strings.Contains(exported, leak) {
			t.Errorf("export contains %q:\n%s", leak, exported)
		}
	}

	// Round trip: the export plans to nothing, in YAML and JSON.
	out := run(0, "config", "plan", "-f", yamlPath, "--detailed-exitcode", "--color", "never")
	if !strings.Contains(out, "No changes") {
		t.Errorf("plan of export: %s", out)
	}
	jsonPath := filepath.Join(dir, "json", "flow.json")
	run(0, "config", "export", "--format", "json", "--out", jsonPath)
	run(0, "config", "plan", "-f", filepath.Dir(jsonPath), "--detailed-exitcode")

	// An edit shows as an update, and a missing instance as a delete.
	edited := strings.Replace(exported, "name: To Do", "name: Backlog", 1)
	editedPath := filepath.Join(dir, "edited", "flow.yaml")
	_ = os.MkdirAll(filepath.Dir(editedPath), 0o755)
	if err := os.WriteFile(editedPath, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	out = run(2, "config", "plan", "-f", editedPath, "--detailed-exitcode", "--color", "never")
	if !strings.Contains(out, `~ update template "cfg-feature"`) || !strings.Contains(out, `steps.todo.name: "To Do" -> "Backlog"`) ||
		!strings.Contains(out, "1 to update, 0 to delete") {
		t.Errorf("plan of edit:\n%s", out)
	}
	// Without --detailed-exitcode a plan with changes still exits 0.
	run(0, "config", "plan", "-f", editedPath)

	// Nothing was written.
	var after map[string]any
	if status, _, err := c.GetJSON("/v1/templates/cfg-feature", &after); err != nil || status != http.StatusOK {
		t.Fatalf("get template: status=%d err=%v", status, err)
	}
	if before["updated_at"] != after["updated_at"] || before["version"] != after["version"] {
		t.Errorf("template changed by read-only commands: before=%v after=%v", before["updated_at"], after["updated_at"])
	}
}

// TestConfigAsCode_ExportKeepsUnreadableProjectID exports as a caller who may
// read an instance but not its project: the instance is exported with the
// project's ID and a warning, the exit status is 1 only with --strict, and no
// plan of that export changes the instance or deletes the project.
func TestConfigAsCode_ExportKeepsUnreadableProjectID(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(writePolicy(t, `{
		"flow": [
			{"project": "*", "principals": ["lead", "limited"], "capabilities": ["project:write", "template:read", "template:write",
				"instance:read", "instance:write", "vocabulary:read"]},
			{"project": "*", "principals": ["lead"], "capabilities": ["project:read"]}
		]
	}`)))
	defer env.Cleanup(t)
	token := func(name string) string { return env.Daemon.SignJWT("id-"+name, name, name, "service") }
	lead := harness.NewClient(env.Daemon.BaseURL(), token("lead"))
	expect(t, lead, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "Secret", "key": "secret", "channel_name": "#secret"}, nil)
	expect(t, lead, http.StatusCreated, "POST", "/v1/instances", map[string]any{"name": "Secret queue", "key": "secret-queue", "template_id": "access-request", "project_id": "secret", "team_id": "t"}, nil)
	expect(t, lead, http.StatusCreated, "POST", "/v1/instances", map[string]any{"name": "Open queue", "key": "open-queue", "template_id": "access-request", "team_id": "t"}, nil)

	dir := t.TempDir()
	run := func(user string, wantCode int, args ...string) string {
		t.Helper()
		cmd := exec.Command(env.Daemon.Binary(), args...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+env.Daemon.BaseURL(), "FLOW_TOKEN="+token(user), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		out, _ := cmd.CombinedOutput()
		if code := cmd.ProcessState.ExitCode(); code != wantCode {
			t.Fatalf("%s: flow %v: exit %d, want %d; output:\n%s", user, args, code, wantCode, out)
		}
		return string(out)
	}

	partial, full := filepath.Join(dir, "partial.yaml"), filepath.Join(dir, "full.yaml")
	const warning = `instance "secret-queue": project: project not readable (needs project:read)`
	if out := run("limited", 1, "config", "export", "--skip-policy", "--strict", "--out", partial); !strings.Contains(out, warning) || !strings.Contains(out, "incomplete") {
		t.Errorf("strict export output:\n%s", out)
	}
	strict, err := os.ReadFile(partial)
	if err != nil {
		t.Fatal(err)
	}
	if out := run("limited", 0, "config", "export", "--skip-policy", "--out", partial); !strings.Contains(out, warning) {
		t.Errorf("export output:\n%s", out)
	}
	data, err := os.ReadFile(partial)
	if err != nil || string(data) != string(strict) {
		t.Fatalf("--strict changes the output (%v):\n%s\n%s", err, strict, data)
	}
	for _, want := range []string{"key: open-queue", "key: secret-queue", "project: prj_", "unresolved:"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("export lacks %q:\n%s", want, data)
		}
	}
	run("limited", 0, "config", "plan", "-f", partial, "--detailed-exitcode")
	if out := run("lead", 0, "config", "plan", "-f", partial, "--detailed-exitcode"); !strings.Contains(out, `= keep project "secret"`) {
		t.Errorf("plan by a caller who may read everything:\n%s", out)
	}

	// Files that declare the instance can't be compared, and nothing is applied.
	run("lead", 0, "config", "export", "--skip-policy", "--out", full)
	if out := run("limited", 1, "config", "plan", "-f", full); !strings.Contains(out, `! not compared: instance "secret-queue"`) || strings.Contains(out, "+ create") {
		t.Errorf("plan of the full export:\n%s", out)
	}
	if out := run("limited", 1, "config", "apply", "-f", full, "--yes"); !strings.Contains(out, "nothing was changed") {
		t.Errorf("apply of the full export:\n%s", out)
	}
}
