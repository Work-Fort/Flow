// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestPolicyProjectID checks rules that name a project by ID or by name: REST,
// MCP and the dry-run must all give the same answer.
func TestPolicyProjectID(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	token := func(name string) string { return env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	kaz := harness.NewClient(env.Daemon.BaseURL(), token("kazw"))

	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	projects, instances := map[string]string{}, map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		projects[name] = create("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
		instances[name] = create("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": name, "project_id": projects[name],
		})
	}
	alpha := projects["alpha"]

	rule := func(principal, project string, caps ...string) map[string]any {
		if len(caps) == 0 {
			caps = []string{"project:read", "instance:read"}
		}
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	var imported struct {
		Warnings []string `json:"warnings"`
	}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("by-id", alpha),
		rule("by-name", "alpha"),
		rule("both", alpha), rule("both", "alpha"),
		rule("name-pattern", "p*"),
		rule("id-pattern", "prj_*"),
		rule("star", "*"),
		rule("own", "self"),
		rule("hook-id", alpha, "webhook:receive:combine"),
		rule("hook-star", "*", "webhook:receive:combine"),
		rule("minter", alpha, "bot:manage"),
	}}, &imported)
	if len(imported.Warnings) != 1 || !strings.Contains(imported.Warnings[0], `"prj_*"`) {
		t.Errorf("import warnings = %q, want one for prj_*", imported.Warnings)
	}

	var key struct {
		Plaintext string `json:"plaintext_api_key"`
	}
	expect(t, kaz, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": "own", "principal": "own", "project": "alpha"}, &key)

	// eval returns the answer of the dry-run.
	eval := func(user, capability, project, callerProject string) bool {
		t.Helper()
		var out struct {
			Allowed bool `json:"allowed"`
		}
		expect(t, kaz, http.StatusOK, "POST", "/v1/policy/check", map[string]any{
			"username": user, "subject": "id-" + user, "capability": capability,
			"target_project": project, "caller_project": callerProject,
		}, &out)
		return out.Allowed
	}
	// check compares a real REST and MCP request with the dry-run, for the
	// target given by ID and by its current name.
	check := func(when, user, project, name string, want bool) {
		t.Helper()
		tok, callerProject := token(user), ""
		if user == "own" {
			tok, callerProject = key.Plaintext, "alpha"
		}
		st, raw, err := harness.NewClient(env.Daemon.BaseURL(), tok).GetJSON("/v1/projects/"+projects[project], nil)
		if err != nil || (st != http.StatusOK && st != http.StatusForbidden) {
			t.Fatalf("%s: %s GET %s: %d %s %v", when, user, project, st, raw, err)
		}
		if got := st == http.StatusOK; got != want {
			t.Errorf("%s: %s on %s: REST = %v, want %v", when, user, project, got, want)
		}
		mc := harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", tok)
		if err := mc.Initialize(); err != nil {
			t.Fatal(err)
		}
		_, err = mc.Call("get_instance_status", map[string]any{"id": instances[project]})
		if err != nil && !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("%s: %s MCP: %v", when, user, err)
		}
		if got := err == nil; got != want {
			t.Errorf("%s: %s on %s: MCP = %v, want %v", when, user, project, got, want)
		}
		for _, given := range []string{projects[project], name} {
			if got := eval(user, "project:read", given, callerProject); got != want {
				t.Errorf("%s: %s on %s: eval %q = %v, want %v", when, user, project, given, got, want)
			}
		}
	}
	for user, want := range map[string]bool{
		"by-id": true, "by-name": true, "both": true, "star": true, "own": true,
		"name-pattern": false, "id-pattern": false, "nobody": false,
	} {
		check("start", user, "alpha", "alpha", want)
		check("start", user, "beta", "beta", user == "star")
	}

	// An unknown project is an error, not an answer.
	for _, field := range []string{"target_project", "caller_project"} {
		for _, unknown := range []string{"prj_00000000", "no-such-project"} {
			expect(t, kaz, http.StatusNotFound, "POST", "/v1/policy/check",
				map[string]any{"username": "star", "capability": "project:read", field: unknown}, nil)
		}
	}

	// Webhooks are global, so a rule by ID does not cover them.
	for user, want := range map[string]bool{"hook-id": false, "hook-star": true} {
		st, _, err := harness.NewClient(env.Daemon.BaseURL(), token(user)).Do("POST", "/v1/webhooks/combine", map[string]any{}, nil)
		if err != nil || (st != http.StatusForbidden) != want {
			t.Errorf("%s webhook = %d (%v), want allowed=%v", user, st, err, want)
		}
		if got := eval(user, "webhook:receive:combine", "", ""); got != want {
			t.Errorf("%s webhook: eval = %v, want %v", user, got, want)
		}
	}

	// A rule by ID covers keys for that project only, given by ID or name.
	minter := harness.NewClient(env.Daemon.BaseURL(), token("minter"))
	n := 0
	for project, status := range map[string]int{
		"alpha": http.StatusCreated, "beta": http.StatusForbidden, "": http.StatusForbidden, alpha: http.StatusCreated,
		projects["beta"]: http.StatusForbidden, "prj_00000000": http.StatusForbidden,
	} {
		n++ // only a super admin may give one agent another key
		expect(t, minter, status, "POST", "/v1/keys", map[string]any{"name": "k", "principal": fmt.Sprintf("agent-new-%d", n), "project": project}, nil)
	}

	var minted struct {
		Key struct {
			Project string `json:"project"`
		} `json:"key"`
	}
	expect(t, minter, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": "k", "principal": "agent-9", "project": alpha}, &minted)
	if minted.Key.Project != "alpha" {
		t.Errorf("key minted by ID has project %q, want the name", minted.Key.Project)
	}

	// Names that look like IDs are refused.
	for _, name := range []string{alpha, "prj_x", " prj_x"} {
		expect(t, kaz, http.StatusUnprocessableEntity, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#x"}, nil)
		expect(t, kaz, http.StatusUnprocessableEntity, "PATCH", "/v1/projects/"+projects["beta"], map[string]any{"name": name}, nil)
	}

	// After a rename the rule by ID stays and the rule by name stops.
	expect(t, kaz, http.StatusOK, "PATCH", "/v1/projects/"+alpha, map[string]any{"name": "gamma"}, nil)
	for user, want := range map[string]bool{"by-id": true, "by-name": false, "both": true, "star": true} {
		check("renamed", user, "alpha", "gamma", want)
	}
	// The key is scoped to the old name. The dry-run knows no such project.
	expect(t, harness.NewClient(env.Daemon.BaseURL(), key.Plaintext), http.StatusForbidden, "GET", "/v1/projects/"+alpha, nil, nil)
}

func TestPolicyProjectID_CLI(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	dir := t.TempDir()
	pol, tests := filepath.Join(dir, "p.hujson"), filepath.Join(dir, "t.hujson")
	run := func(args ...string) (stdout, stderr string, err error) {
		cmd := exec.Command(env.Daemon.Binary(), args...)
		cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		err = cmd.Run()
		return out.String(), errOut.String(), err
	}
	write := func(path string, doc any) {
		t.Helper()
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	test := func(fields map[string]any) {
		tc := map[string]any{"name": "bob reads", "username": "bob", "capability": "project:read", "expect": "allow"}
		for k, v := range fields {
			tc[k] = v
		}
		write(tests, map[string]any{"tests": []any{tc}})
	}
	write(pol, map[string]any{"flow": []any{
		map[string]any{"project": "prj_00000000", "principals": []string{"bob"}, "capabilities": []string{"project:read"}},
	}})

	test(map[string]any{"project": "alpha", "project_id": "prj_00000000"})
	if out, errOut, err := run("policy", "check", pol, tests); err != nil || errOut != "" {
		t.Errorf("both given: err=%v out=%s stderr=%s", err, out, errOut)
	}
	// This passed before, although the rule did nothing in a real request.
	test(map[string]any{"project": "prj_00000000"})
	if out, errOut, err := run("policy", "check", pol, tests); err == nil || !strings.Contains(errOut, "WARNING: bob reads: ") {
		t.Errorf("ID given as name: err=%v out=%s stderr=%s", err, out, errOut)
	}

	test(map[string]any{"project_id": "prj_00000000"})
	db := filepath.Join(dir, "offline.db")
	if out, errOut, err := run("admin", "policy", "import", "--db", db, "--tests", tests, pol); err != nil ||
		!strings.Contains(errOut, `no project has the ID "prj_00000000"`) {
		t.Errorf("offline import: err=%v out=%s stderr=%s", err, out, errOut)
	}
}
