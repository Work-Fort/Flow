// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWakeRules_NeedScheduleWrite checks over REST and with flow config apply
// that adding or changing a rule with a wake action takes schedule:write, and
// that other edits of an instance that has one don't.
func TestWakeRules_NeedScheduleWrite(t *testing.T) {
	dir := t.TempDir()
	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{"flow": [
		{"project": "*", "principals": ["editor", "waker"], "capabilities": [
			"project:read", "project:write", "template:read", "template:write", "instance:read", "instance:write",
			"vocabulary:read", "vocabulary:write"]},
		{"project": "*", "principals": ["waker"], "capabilities": ["schedule:write"]},
		{"project": "*", "principals": ["ops"], "capabilities": ["policy:operate"]}
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvPolicyFile(polPath))
	t.Cleanup(func() { env.Cleanup(t) })
	token := func(name string) string { return env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	editor := harness.NewClient(env.Daemon.BaseURL(), token("editor"))
	waker := harness.NewClient(env.Daemon.BaseURL(), token("waker"))

	// REST.
	wake := func(prompt string, disabled bool) map[string]any {
		return map[string]any{"key": "tell", "on": "item.entered_step", "disabled": disabled,
			"do": []any{map[string]any{"wake": map[string]any{"agent_id": "asker", "prompt": prompt}}}}
	}
	body := func(rules ...any) map[string]any { return map[string]any{"rules": rules} }
	create := body(wake("one", false))
	create["template_id"], create["team_id"], create["name"], create["key"] = "tpl_builtin_dual_forge_sdlc", "team-eng", "Rest", "rest"
	const path = "/v1/instances/rest"
	expect(t, editor, http.StatusForbidden, "POST", "/v1/instances", create, nil)
	expect(t, waker, http.StatusCreated, "POST", "/v1/instances", create, nil)
	expect(t, editor, http.StatusForbidden, "PATCH", path, body(wake("two", false)), nil)
	expect(t, editor, http.StatusOK, "PATCH", path, map[string]any{"name": "Renamed", "rules": []any{wake("one", false),
		map[string]any{"key": "note", "on": "item.created", "do": []any{map[string]any{"post": map[string]any{"channel": "c", "text": "x"}}}}}}, nil)
	expect(t, editor, http.StatusOK, "PATCH", path, body(wake("one", true)), nil)
	expect(t, editor, http.StatusForbidden, "PATCH", path, body(wake("one", false)), nil)
	expect(t, waker, http.StatusOK, "PATCH", path, body(wake("two", false)), nil)
	expect(t, waker, http.StatusNoContent, "DELETE", path, nil, nil)

	// flow config apply is for admins only, who have schedule:write too.
	run := func(who string, args ...string) (string, error) {
		cmd := exec.Command(env.Daemon.Binary(), append([]string{"config"}, args...)...)
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+env.Daemon.BaseURL(), "FLOW_TOKEN="+token(who),
			"XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	base, app := filepath.Join(dir, "base.yaml"), filepath.Join(dir, "app.yaml")
	if out, err := run("ops", "export", "--skip-policy", "--out", base); err != nil {
		t.Fatalf("export: %v\n%s", err, out)
	}
	apply := func(who string, ok bool, name, when, text, prompt string) {
		t.Helper()
		if err := os.WriteFile(app, []byte(`
templates:
  - key: cfg-wake
    name: Config Wake
    steps:
      - {key: todo, name: To Do, type: task, position: 0}
      - {key: done, name: Done, type: task, position: 1}
    transitions:
      - {key: finish, name: Finish, from: todo, to: done}
instances:
  - key: cfg-wake
    name: `+name+`
    template: cfg-wake
    team_id: team-cfg
    rules:
      - key: tell
        on: item.entered_step
        when: to_step == "`+when+`"
        do:
          - create_item: {title: Follow up, priority: normal}
          - wake: {agent_id: asker, prompt: `+prompt+`}
      - key: note
        on: item.created
        do:
          - post: {channel: c, text: `+text+`}
`), 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := run(who, "apply", "--yes", "--color", "never", "-f", base, "-f", app)
		if (err == nil) != ok || !ok && (!strings.Contains(out, "403") || !strings.Contains(out, "policy:operate")) {
			t.Fatalf("apply by %s: %v, want success %v\n%s", who, err, ok, out)
		}
	}
	apply("editor", false, "One", "done", "x", "one")
	apply("waker", false, "One", "done", "x", "one")
	apply("ops", true, "One", "done", "x", "one")
	apply("ops", true, "Two", "done", "y", "one") // the name and the other rule
	apply("ops", true, "Two", "todo", "y", "two")
}
