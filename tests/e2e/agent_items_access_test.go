// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestAgentItemsAccess checks that naming another agent shows only the items
// and project the caller may read, over MCP, REST and the CLI, and that callers
// still see everything assigned to themselves.
func TestAgentItemsAccess(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	env.Hive.SeedPoolAgent("worker", "worker", "tm_1")
	kaz := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-kazw", "kazw", "kazw", nil))

	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	instances, items := map[string]string{}, map[string]string{}
	for _, name := range []string{"alpha", "beta", "unbound"} {
		body := map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": name}
		if name != "unbound" {
			body["project_id"] = create("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
		}
		instances[name] = create("/v1/instances", body)
		items[name] = create("/v1/instances/"+instances[name]+"/items", map[string]any{"title": name, "assigned_agent_id": "worker"})
	}
	create("/v1/instances/"+instances["beta"]+"/items", map[string]any{"title": "nobody's"})

	caps := []string{"work_item:read", "project:read"}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "alpha", "principals": []string{"in-alpha"}, "capabilities": caps},
		map[string]any{"project": "beta", "principals": []string{"in-beta"}, "capabilities": caps},
		map[string]any{"project": "*", "principals": []string{"everywhere"}, "capabilities": caps},
		map[string]any{"project": "self", "principals": []string{"worker"}, "capabilities": caps},
		map[string]any{"project": "*", "principals": []string{"no-items"}, "capabilities": []string{"template:read"}},
	}}, nil)

	dir := t.TempDir()
	type user struct {
		rest *harness.Client
		mcp  *harness.MCPClient
		file string
	}
	users := map[string]user{}
	// Everyone's own project is alpha.
	for _, name := range []string{"in-alpha", "in-beta", "everywhere", "worker", "no-items"} {
		var key struct {
			Plaintext string `json:"plaintext_api_key"`
		}
		expect(t, kaz, http.StatusCreated, "POST", "/v1/keys", map[string]any{"name": name, "principal": name, "project": "alpha"}, &key)
		u := user{harness.NewClient(env.Daemon.BaseURL(), key.Plaintext), harness.NewMCPClient(env.Daemon.BaseURL()+"/mcp", key.Plaintext), filepath.Join(dir, name)}
		if err := u.mcp.Initialize(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(u.file, []byte(key.Plaintext), 0o600); err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}

	type item struct {
		ID string `json:"id"`
	}
	same := func(what string, got []item, want ...string) {
		t.Helper()
		var gotIDs, wantIDs []string
		for _, it := range got {
			gotIDs = append(gotIDs, it.ID)
		}
		for _, name := range want {
			wantIDs = append(wantIDs, items[name])
		}
		slices.Sort(gotIDs)
		slices.Sort(wantIDs)
		if !slices.Equal(gotIDs, wantIDs) {
			t.Errorf("%s: items %v, want %v (%v)", what, gotIDs, wantIDs, want)
		}
	}
	mine := func(who string, args map[string]any) []item {
		t.Helper()
		raw, err := users[who].mcp.Call("list_my_work_items", args)
		if err != nil {
			t.Fatalf("list_my_work_items %v as %s: %v", args, who, err)
		}
		var out []item
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return out
	}
	named := map[string]any{"agent_id": "worker"}

	for who, want := range map[string][]string{
		"in-alpha": {"alpha"}, "in-beta": {"beta"}, "no-items": nil, "everywhere": {"alpha", "beta", "unbound"},
	} {
		same("MCP as "+who, mine(who, named), want...)

		var found []item
		for _, it := range searchItems(t, users[who].rest, "assignee=worker").GetItems() {
			found = append(found, item{ID: it.GetId()})
		}
		same("REST search as "+who, found, want...)

		code, out, errOut := runFlowCLI(t, env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
			[]string{"FLOW_URL=" + env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + users[who].file}, "items", "search", "--assignee", "worker", "--json")
		if code != 0 {
			t.Fatalf("CLI search as %s: %d %s", who, code, errOut)
		}
		for name, id := range items {
			if got := strings.Contains(out, id); got != slices.Contains(want, name) {
				t.Errorf("CLI search as %s shows the %s item: %v", who, name, got)
			}
		}

		for name, id := range instances {
			path := "/v1/instances/" + id + "/items?agent_id=" + url.QueryEscape("worker")
			if !slices.Contains(want, name) {
				expect(t, users[who].rest, http.StatusForbidden, "GET", path, nil, nil)
				continue
			}
			var listed []item
			expect(t, users[who].rest, http.StatusOK, "GET", path, nil, &listed)
			same("REST list as "+who, listed, name)
		}
	}

	// The worker's own items, by default and by name.
	same("own items", mine("worker", map[string]any{}), "alpha", "beta", "unbound")
	same("own items by name", mine("worker", named), "alpha", "beta", "unbound")
	same("a caller without items", mine("in-alpha", map[string]any{}))

	project := func(who string, args map[string]any) (string, error) {
		t.Helper()
		raw, err := users[who].mcp.Call("get_my_project", args)
		if err != nil {
			return "", err
		}
		var out struct {
			Project struct {
				Name string `json:"name"`
			} `json:"project"`
		}
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return out.Project.Name, nil
	}
	_, unclaimed := project("in-alpha", named)
	expect(t, kaz, http.StatusOK, "POST", "/v1/scheduler/_diag/claim", map[string]any{
		"role": "developer", "project": "beta", "workflow_id": "wf-1", "lease_ttl_seconds": 60,
	}, nil)
	for _, who := range []string{"in-beta", "everywhere"} {
		if got, err := project(who, named); err != nil || got != "beta" {
			t.Errorf("project of worker as %s = %q, %v, want beta", who, got, err)
		}
	}
	// A claim the caller may not read looks like no claim.
	if _, err := project("in-alpha", named); err == nil || unclaimed == nil || err.Error() != unclaimed.Error() {
		t.Errorf("project of worker as in-alpha: %v, want %v", err, unclaimed)
	}
	if got, err := project("worker", map[string]any{}); err == nil {
		// Its key is bound to alpha, so "self" does not cover beta.
		t.Errorf("own project without project:read = %q", got)
	}
}
