// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestPolicyCreateOnly checks that work_item:create allows creating items in the
// first step and commenting on items, and no change of an existing item, in a
// rule for a whole project and in one for a single instance.
func TestPolicyCreateOnly(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	token := func(name string) string { return env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	kaz := harness.NewClient(base, token("kazw"))
	create := func(c *harness.Client, path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, c, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	project := create(kaz, "/v1/projects", map[string]any{"name": "software", "channel_name": "#software"})
	instance := func(key string) string {
		return create(kaz, "/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "tm_1", "name": key, "key": key, "project_id": project,
		})
	}
	insA, insB := instance("proposals"), instance("internal")
	existing := create(kaz, "/v1/instances/"+insA+"/items", map[string]any{"title": "there before"})
	hidden := create(kaz, "/v1/instances/"+insB+"/items", map[string]any{"title": "elsewhere"})

	caps := []string{"instance:read", "work_item:read", "work_item:create"}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"id": "wide", "project": "software", "principals": []string{"wide"}, "capabilities": caps},
		map[string]any{"id": "narrow", "project": "software", "instances": []string{"proposals"}, "principals": []string{"narrow"}, "capabilities": caps},
	}}, nil)

	for _, name := range []string{"wide", "narrow"} {
		t.Run(name, func(t *testing.T) {
			c := harness.NewClient(base, token(name))
			own := create(c, "/v1/instances/"+insA+"/items", map[string]any{"title": "from " + name, "description": "why", "priority": "high"})
			comment := create(c, "/v1/items/"+own+"/comments", map[string]any{"body": "more", "notify_sharkfin": false})
			expect(t, c, http.StatusOK, "PATCH", "/v1/items/"+own+"/comments/"+comment, map[string]any{"body": "even more"}, nil)
			create(c, "/v1/items/"+existing+"/comments", map[string]any{"body": "me too", "notify_sharkfin": false})

			for _, id := range []string{own, existing} {
				for _, r := range []struct {
					method, path string
					body         any
				}{
					{"POST", "/transition", map[string]any{"transition_id": "trn_df_start"}},
					{"POST", "/approve", map[string]any{}},
					{"POST", "/reject", map[string]any{"comment": "no"}},
					{"PATCH", "", map[string]any{"title": "x"}},
					{"PATCH", "", map[string]any{"fields_patch": map[string]any{"a": "b"}}},
					{"PATCH", "", map[string]any{"assigned_agent_id": name}},
					{"POST", "/links", map[string]any{"service_type": "pr", "adapter": "github", "external_id": "1"}},
					{"POST", "/sync", nil},
					{"POST", "/close-pr", map[string]any{"comment": "x"}},
					{"POST", "/gate-card", map[string]any{"channel": "software"}},
				} {
					expect(t, c, http.StatusForbidden, r.method, "/v1/items/"+id+r.path, r.body, nil)
				}
			}
			expect(t, c, http.StatusForbidden, "POST", "/v1/instances/"+insA+"/adopt-pr", map[string]any{"pr_number": 1}, nil)
			expect(t, c, http.StatusForbidden, "POST", "/v1/milestones", map[string]any{"key": "m", "name": "m", "scope_type": "project", "scope_id": project}, nil)

			var got struct {
				Title         string `json:"title"`
				CurrentStepID string `json:"current_step_id"`
				CanWrite      bool   `json:"can_write"`
				CanComment    bool   `json:"can_comment"`
			}
			expect(t, c, http.StatusOK, "GET", "/v1/items/"+own, nil, &got)
			if got.Title != "from "+name || got.CurrentStepID != "stp_df_triage" || got.CanWrite || !got.CanComment {
				t.Errorf("own item = %+v, want it unchanged in triage, to comment on only", got)
			}

			// Only the rule for the whole project reaches the other instance.
			status := http.StatusCreated
			if name == "narrow" {
				status = http.StatusForbidden
			}
			expect(t, c, status, "POST", "/v1/instances/"+insB+"/items", map[string]any{"title": "x"}, nil)
			expect(t, c, status, "POST", "/v1/items/"+hidden+"/comments", map[string]any{"body": "x", "notify_sharkfin": false}, nil)

			mc := harness.NewMCPClient(base+"/mcp", token(name))
			if err := mc.Initialize(); err != nil {
				t.Fatal(err)
			}
			for tool, args := range map[string]map[string]any{
				"create_work_item":  {"instance_id": insA, "title": "by MCP"},
				"comment_work_item": {"id": own, "body": "by MCP", "notify_sharkfin": false},
			} {
				if _, err := mc.Call(tool, args); err != nil {
					t.Errorf("MCP %s: %v", tool, err)
				}
			}
			for tool, args := range map[string]map[string]any{
				"transition_work_item": {"id": own, "transition_id": "trn_df_start"},
				"approve_work_item":    {"id": own},
				"reject_work_item":     {"id": own},
				"assign_work_item":     {"id": own, "agent_id": name},
				"update_work_item":     {"id": own, "title": "x"},
			} {
				if _, err := mc.Call(tool, args); err == nil || !strings.Contains(err.Error(), "permission denied") {
					t.Errorf("MCP %s: %v, want permission denied", tool, err)
				}
			}
		})
	}
}
