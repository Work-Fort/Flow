// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const e2ePolicy = `{
	// HuJSON comment
	"channels": {"general": ["*"]},
	"groups": {"admin": ["alice"], "agent-operations": ["ops"], "team": []},
	"flow": [
		{"project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"project": "*", "principals": ["group:agent-operations"], "capabilities": ["policy:operate", "bot:manage"]},
		{"project": "*", "principals": ["group:team"], "capabilities": ["template:read"]}
	]
}`

// expect sends one request and fails unless it returns status.
func expect(t *testing.T, c *harness.Client, status int, method, path string, body, out any) {
	t.Helper()
	st, raw, err := c.Do(method, path, body, out)
	if err != nil || st != status {
		t.Fatalf("%s %s: status=%d want %d body=%s err=%v", method, path, st, status, raw, err)
	}
}

type policyView struct {
	Revision int64               `json:"revision"`
	Source   string              `json:"source"`
	Groups   map[string][]string `json:"groups"`
}

func TestPolicyStore_CutoverTiersAndRestart(t *testing.T) {
	// One SQLite file (or the shared Postgres database) across the restart.
	dir := t.TempDir()
	polPath := filepath.Join(dir, "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(e2ePolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	var dbArgs []string
	if *backendFlag != "postgres" {
		dbArgs = []string{"--db", filepath.Join(dir, "flow.db")}
	}

	env := harness.NewEnv(t, harness.WithEnvPolicyFile(polPath), harness.WithEnvExtraArgs(dbArgs...))
	defer env.Cleanup(t)

	client := func(e *harness.Env, name string) *harness.Client {
		return harness.NewClient(e.Daemon.BaseURL(), e.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	alice, ops, agent := client(env, "alice"), client(env, "ops"), client(env, "agent-1")
	join := map[string]any{"principals": []string{"agent-1"}}

	var view policyView
	expect(t, alice, http.StatusOK, "GET", "/v1/policy", nil, &view)
	if view.Source != "file" || view.Revision != 0 {
		t.Fatalf("before cutover: %+v", view)
	}
	expect(t, agent, http.StatusForbidden, "GET", "/v1/policy", nil, nil)
	expect(t, ops, http.StatusConflict, "POST", "/v1/policy/groups/team/members", join, nil)

	doc := map[string]any{"groups": map[string]any{"admin": []string{"alice"}}, "flow": []any{}}
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/import", doc, nil)

	// Live cutover. JSON is valid HuJSON; comments are covered by the CLI path.
	imported := map[string]any{
		"groups": map[string]any{"admin": []string{"alice"}, "agent-operations": []string{"ops"}, "team": []string{}},
		"flow": []any{
			map[string]any{"id": "r-admin", "project": "*", "principals": []string{"group:admin"}, "capabilities": []string{"*"}},
			map[string]any{"project": "*", "principals": []string{"group:agent-operations"}, "capabilities": []string{"policy:operate", "bot:manage"}},
			map[string]any{"project": "*", "principals": []string{"group:team"}, "capabilities": []string{"template:read"}},
		},
	}
	expect(t, alice, http.StatusOK, "POST", "/v1/policy/import", imported, nil)
	expect(t, alice, http.StatusOK, "GET", "/v1/policy", nil, &view)
	if view.Source != "database" || view.Revision != 1 {
		t.Fatalf("after cutover: %+v", view)
	}

	// Delegated operator onboards an agent, effective immediately.
	expect(t, agent, http.StatusForbidden, "GET", "/v1/templates", nil, nil)
	expect(t, ops, http.StatusOK, "POST", "/v1/policy/groups/team/members", join, nil)
	expect(t, agent, http.StatusOK, "GET", "/v1/templates", nil, nil)

	// ...but cannot reach the super-admin tier by any route.
	self := map[string]any{"principals": []string{"ops"}}
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/groups/admin/members", self, nil)
	expect(t, ops, http.StatusForbidden, "DELETE", "/v1/policy/groups/admin/members/alice", nil, nil)
	expect(t, ops, http.StatusForbidden, "DELETE", "/v1/policy/rules/r-admin", nil, nil)
	expect(t, ops, http.StatusForbidden, "PATCH", "/v1/policy/rules/r-admin", map[string]any{"project": "x"}, nil)
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/rules",
		map[string]any{"project": "*", "principals": []string{"ops"}, "capabilities": []string{"*"}}, nil)
	expect(t, ops, http.StatusForbidden, "PUT", "/v1/policy",
		map[string]any{"expected_revision": 2, "groups": map[string]any{}, "flow": []any{}}, nil)
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/rollback", map[string]any{"revision": 1}, nil)
	for _, key := range []map[string]any{
		{"name": "k", "principal": "alice"},
		{"name": "k", "principal": "someone", "groups": []string{"admin"}},
		{"name": "k", "principal": "someone", "groups": []string{"agent-operations"}},
		{"name": "k", "principal": "ops"},
		{"name": "k", "principal": "agent-1"},
		{"name": "k", "principal": "agent-2", "groups": []string{"team"}},
	} {
		expect(t, ops, http.StatusForbidden, "POST", "/v1/keys", key, nil)
	}
	expect(t, ops, http.StatusCreated, "POST", "/v1/keys",
		map[string]any{"name": "k", "principal": "agent-2"}, nil)

	// Stale writes conflict.
	expect(t, ops, http.StatusConflict, "DELETE", "/v1/policy/groups/team/members/agent-1?expected_revision=1", nil, nil)

	// SIGHUP in database mode does not fall back to the file.
	if err := syscall.Kill(env.Daemon.PID(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	expect(t, agent, http.StatusOK, "GET", "/v1/templates", nil, nil)

	var events struct {
		Events []struct {
			Type string `json:"type"`
		} `json:"events"`
	}
	expect(t, alice, http.StatusOK, "GET", "/v1/audit?event_type=policy_imported", nil, &events)
	if len(events.Events) != 1 {
		t.Fatalf("policy_imported events = %+v", events)
	}

	// Restart without --policy-file: the database policy persists. The
	// Postgres harness resets the database on start, so only SQLite restarts.
	if *backendFlag == "postgres" {
		return
	}
	env.Daemon.Stop(t)
	env2 := harness.NewEnv(t, harness.WithEnvExtraArgs(append(dbArgs, "--bootstrap-admin", "kazw")...))
	defer env2.Cleanup(t)

	expect(t, client(env2, "agent-1"), http.StatusOK, "GET", "/v1/templates", nil, nil)
	expect(t, client(env2, "nobody"), http.StatusForbidden, "GET", "/v1/templates", nil, nil)

	// The bootstrap admin holds everything although no rule names it.
	kaz := client(env2, "kazw")
	expect(t, kaz, http.StatusOK, "GET", "/v1/policy", nil, &view)
	if view.Source != "database" || view.Revision != 2 {
		t.Fatalf("after restart: %+v", view)
	}
	expect(t, kaz, http.StatusOK, "PUT", "/v1/policy",
		map[string]any{"expected_revision": 2, "groups": map[string]any{}, "flow": []any{}}, nil)
	expect(t, client(env2, "alice"), http.StatusForbidden, "GET", "/v1/policy", nil, nil)
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/rollback", map[string]any{"revision": 2}, nil)
	expect(t, client(env2, "alice"), http.StatusOK, "GET", "/v1/policy", nil, nil)
}

func TestPolicyStore_BootstrapOnEmptyDatabase(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)

	kaz := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-k", "kazw", "Kaz", nil))
	other := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-o", "other", "Other", nil))

	expect(t, other, http.StatusForbidden, "GET", "/v1/templates", nil, nil)
	expect(t, kaz, http.StatusOK, "GET", "/v1/templates", nil, nil)
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/groups/team/members", map[string]any{"principals": []string{"other"}}, nil)
	expect(t, kaz, http.StatusCreated, "POST", "/v1/policy/rules",
		map[string]any{"project": "*", "principals": []string{"group:team"}, "capabilities": []string{"template:read"}}, nil)
	expect(t, other, http.StatusOK, "GET", "/v1/templates", nil, nil)
}

func TestPolicyStore_InactiveRefusesWrites(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)

	c := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-x", "x", "X", nil))
	expect(t, c, http.StatusOK, "GET", "/v1/templates", nil, nil)
	expect(t, c, http.StatusConflict, "POST", "/v1/policy/groups/admin/members", map[string]any{"principals": []string{"x"}}, nil)
	expect(t, c, http.StatusConflict, "POST", "/v1/policy/import", map[string]any{"flow": []any{}}, nil)
}

func TestPolicyStore_CLI(t *testing.T) {
	dir := t.TempDir()
	polPath := filepath.Join(dir, "permissions.hujson")
	testsPath := filepath.Join(dir, "tests.hujson")
	if err := os.WriteFile(polPath, []byte(e2ePolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	token := env.JWKS.SignJWTWithGroups("id-k", "kazw", "Kaz", nil)

	run := func(wantOK bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(env.Daemon.Binary(), args...)
		// Drop inherited FLOW_* settings: a client certificate would
		// replace the bearer token.
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(kv, "FLOW_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		cmd.Env = append(cmd.Env, "FLOW_URL="+env.Daemon.BaseURL(), "FLOW_TOKEN="+token,
			"XDG_CONFIG_HOME="+dir, "XDG_STATE_HOME="+dir)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err == nil) != wantOK {
			t.Fatalf("flow %v: err=%v output=%s", args, err, out)
		}
		return string(out)
	}
	contains := func(out, want string) {
		t.Helper()
		if !strings.Contains(out, want) {
			t.Fatalf("output lacks %q: %s", want, out)
		}
	}

	// HuJSON with comments imports through the live CLI.
	contains(run(true, "policy", "import", polPath), `"revision": 1`)
	contains(run(true, "policy", "show"), `"source": "database"`)
	contains(run(true, "policy", "groups", "add-member", "team", "agent-1", "agent-2"), `"revision": 2`)
	contains(run(true, "policy", "groups", "remove-member", "team", "agent-2", "--comment", "gone"), `"comment": "gone"`)
	contains(run(true, "policy", "groups", "list"), "agent-1")
	contains(run(true, "policy", "rules", "add", "--id", "r1", "--project", "flow",
		"--principal", "group:team", "--capability", "work_item:write"), `"rule_id": "r1"`)
	contains(run(true, "policy", "rules", "update", "r1", "--capability", "work_item:read"), `"revision": 5`)
	run(false, "policy", "eval", "work_item:read", "--username", "agent-1", "--project", "flow")
	expect(t, harness.NewClient(env.Daemon.BaseURL(), token), http.StatusCreated, "POST", "/v1/projects",
		map[string]any{"name": "flow", "channel_name": "#flow"}, nil)
	contains(run(true, "policy", "eval", "work_item:read", "--username", "agent-1", "--project", "flow"), `"allowed": true`)
	run(false, "policy", "rules", "delete", "r1", "--expected-revision", "1")
	contains(run(true, "policy", "rules", "delete", "r1"), `"revision": 6`)
	contains(run(true, "policy", "rules", "list"), "group:admin")
	contains(run(true, "policy", "rollback", "1"), `"source": "rollback"`)
	contains(run(true, "policy", "revisions", "--limit", "1"), `"revision": 7`)
	contains(run(true, "policy", "revisions", "1"), "agent-operations")

	// Offline import: failing assertions commit nothing.
	db := filepath.Join(dir, "offline.db")
	suite := func(expect string) {
		body := `{"tests":[{"name":"alice","username":"alice","project":"flow","capability":"project:write","expect":"` + expect + `"}]}`
		if err := os.WriteFile(testsPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	suite("deny")
	contains(run(false, "admin", "policy", "import", "--db", db, "--tests", testsPath, polPath), "nothing imported")
	suite("allow")
	contains(run(true, "admin", "policy", "import", "--db", db, "--tests", testsPath, polPath), "imported policy revision 1")
}
