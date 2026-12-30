// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// A caller with agent:read on one project sees only their own teams, and an
// ETag stops matching as soon as they leave one.
func TestPrincipals_ScopedToTeams(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=boss"))
	defer env.Cleanup(t)
	ann := harness.HivePrincipal{Kind: "user", Principal: "sub-ann", Username: "ann", Teams: []string{"a"}}
	bob := harness.HivePrincipal{Kind: "user", Principal: "sub-bob", Username: "bob", Teams: []string{"b"}}
	bot := harness.HivePrincipal{Kind: "agent", Principal: "bot", Username: "bot", Teams: []string{"a", "b"}, TeamID: "tm-b", AgentAccessState: harness.AgentActive}
	env.Hive.SetPrincipals(ann, bob, bot)
	teamB := harness.HiveTeam{ID: "tm-b", Slug: "b", Members: []harness.HivePrincipal{bob, bot}}
	env.Hive.SetTeams(harness.HiveTeam{ID: "tm-a", Slug: "a", Members: []harness.HivePrincipal{ann, bot}}, teamB)

	type principal struct {
		Principal string   `json:"principal"`
		Teams     []string `json:"teams"`
		TeamID    string   `json:"team_id"`
	}
	get := func(name, etag string) (int, string, []principal) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.Daemon.BaseURL()+"/v1/principals", nil)
		if err != nil {
			t.Fatal(err)
		}
		if name != "" {
			req.Header.Set("Authorization", "Bearer "+env.Daemon.SignJWT("sub-"+name, name, name, "user"))
		}
		if etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Principals []principal `json:"principals"`
		}
		if resp.StatusCode == http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
				t.Fatal(err)
			}
		}
		return resp.StatusCode, resp.Header.Get("ETag"), out.Principals
	}

	boss := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-boss", "boss", "boss", "user"))
	expect(t, boss, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "app", "channel_name": "#app"}, nil)
	expect(t, boss, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "app", "principals": []string{"ann", "bob"}, "capabilities": []string{"agent:read"}},
	}}, nil)

	if st, _, list := get("boss", ""); st != http.StatusOK || len(list) != 3 {
		t.Errorf("admin = %d %+v", st, list)
	}
	if st, _, _ := get("", ""); st != http.StatusUnauthorized {
		t.Errorf("anonymous = %d", st)
	}
	if st, _, _ := get("nobody", ""); st != http.StatusForbidden {
		t.Errorf("without a grant = %d", st)
	}
	st, etag, list := get("ann", "")
	if st != http.StatusOK || len(list) != 2 || list[0].Principal != "sub-ann" || list[1].Principal != "bot" ||
		!slices.Equal(list[1].Teams, []string{"a"}) || list[1].TeamID != "" {
		t.Fatalf("ann = %d %+v", st, list)
	}
	if st, _, _ := get("ann", etag); st != http.StatusNotModified {
		t.Errorf("unchanged = %d", st)
	}
	if st, _, _ := get("bob", etag); st != http.StatusOK {
		t.Errorf("bob with ann's ETag = %d", st)
	}
	env.Hive.SetTeams(harness.HiveTeam{ID: "tm-a", Slug: "a", Members: []harness.HivePrincipal{bot}}, teamB)
	if st, _, list := get("ann", etag); st != http.StatusOK || len(list) != 1 || list[0].Principal != "sub-ann" || len(list[0].Teams) != 0 {
		t.Errorf("after leaving the team = %d %+v", st, list)
	}
}
