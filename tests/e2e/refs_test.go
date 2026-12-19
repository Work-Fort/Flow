// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

func TestRefs_RestrictedAudienceAndRBAC(t *testing.T) {
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{
		"flow": [
			{"project": "*", "principals": ["alice"], "capabilities": ["*"]},
			{"project": "alpha", "principals": ["bob"], "capabilities": ["work_item:read", "instance:read"]},
			{"project": "*", "principals": ["dave"], "capabilities": ["work_item:read"]}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvPolicyFile(polPath),
		harness.WithEnvExtraArgs("--oidc-refs-audiences", "chat"),
	)
	defer env.Cleanup(t)

	alice := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("u1", "alice", "Alice", nil))
	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if st, raw, err := alice.PostJSON(path, body, &out); err != nil || st != http.StatusCreated {
			t.Fatalf("POST %s: %d %s %v", path, st, raw, err)
		}
		return out.ID
	}
	items := map[string]string{}
	instances := map[string]string{}
	projects := map[string]string{}
	for _, name := range []string{"alpha", "beta"} {
		projects[name] = create("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
		inst := create("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": name + "-sdlc", "project_id": projects[name],
		})
		instances[name] = inst
		items[name] = create("/v1/instances/"+inst+"/items", map[string]any{"title": name + " item"})
	}
	ids := map[string]any{"ids": []string{items["alpha"], items["beta"], "stp_df_triage"}}

	type entry struct {
		Title  string `json:"title"`
		Status string `json:"status"`
		URL    string `json:"url"`
	}
	var out struct {
		Refs map[string]entry `json:"refs"`
	}
	bob := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTForAudience("u2", "bob", "chat", nil))
	if st, raw, err := bob.PostJSON("/v1/refs", ids, &out); err != nil || st != http.StatusOK {
		t.Fatalf("POST /v1/refs: %d %s %v", st, raw, err)
	}
	want := entry{
		Title:  "alpha item",
		Status: "Triage / GitHub Issue",
		URL:    "/flow/work-items/" + items["alpha"] + "?project_id=" + projects["alpha"],
	}
	if len(out.Refs) != 1 || out.Refs[items["alpha"]] != want {
		t.Fatalf("refs = %+v, want only %+v", out.Refs, want)
	}

	// Instances resolve to their board, with and without a project.
	unbound := create("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": "unbound",
	})
	insIDs := map[string]any{"ids": []string{instances["alpha"], instances["beta"], unbound, "ins_missing", items["alpha"]}}
	board := func(title, id, query string) entry {
		return entry{Title: title, Status: "active", URL: "/flow/work-items?view=board&instance_id=" + id + query}
	}
	alphaBoard := board("alpha-sdlc", instances["alpha"], "&project_id="+projects["alpha"])
	for _, tc := range []struct {
		subject, user, audience string
		want                    map[string]entry
	}{
		{"u2", "bob", "chat", map[string]entry{instances["alpha"]: alphaBoard, items["alpha"]: want}},
		{"u3", "dave", "chat", map[string]entry{items["alpha"]: want}},
		{"u1", "alice", "chat", map[string]entry{
			instances["alpha"]: alphaBoard,
			instances["beta"]:  board("beta-sdlc", instances["beta"], "&project_id="+projects["beta"]),
			unbound:            board("unbound", unbound, ""),
			items["alpha"]:     want,
		}},
	} {
		var got struct {
			Refs map[string]entry `json:"refs"`
		}
		c := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTForAudience(tc.subject, tc.user, tc.audience, nil))
		if st, raw, err := c.PostJSON("/v1/refs", insIDs, &got); err != nil || st != http.StatusOK {
			t.Fatalf("%s POST /v1/refs: %d %s %v", tc.user, st, raw, err)
		}
		if !maps.Equal(got.Refs, tc.want) {
			t.Errorf("%s instance refs = %+v, want %+v", tc.user, got.Refs, tc.want)
		}
	}

	// The same token is refused everywhere else, whatever the policy grants.
	restricted := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTForAudience("u1", "alice", "chat", nil))
	for _, call := range []struct{ method, path string }{
		{http.MethodGet, "/v1/items/" + items["alpha"]},
		{http.MethodGet, "/v1/templates"},
		{http.MethodPost, "/v1/instances"},
		{http.MethodPost, "/mcp"},
	} {
		if st, raw, _ := restricted.Do(call.method, call.path, nil, nil); st != http.StatusForbidden {
			t.Errorf("%s %s = %d %s, want 403", call.method, call.path, st, raw)
		}
	}

	// Full-audience tokens keep working, and unknown audiences get 401.
	if st, raw, err := alice.PostJSON("/v1/refs", ids, &out); err != nil || st != http.StatusOK || len(out.Refs) != 3 {
		t.Fatalf("alice POST /v1/refs: %d %s %v", st, raw, err)
	}
	other := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTForAudience("u1", "alice", "other", nil))
	if st, _, _ := other.PostJSON("/v1/refs", ids, nil); st != http.StatusUnauthorized {
		t.Errorf("unknown audience = %d, want 401", st)
	}
}
