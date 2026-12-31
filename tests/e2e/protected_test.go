// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const protectedPolicy = `{
	"groups": {"admin": ["boss"], "onlookers": ["olga"], "team": ["dev"]},
	"flow": [
		{"id": "r-admin", "project": "*", "principals": ["group:admin"], "capabilities": ["*"]},
		{"id": "r-write", "project": "*", "principals": ["dev", "ops"], "capabilities": ["project:read", "project:write", "template:read", "template:write",
			"instance:read", "instance:write", "work_item:read", "work_item:write"]},
		{"id": "r-ops", "project": "*", "principals": ["ops"], "capabilities": ["policy:operate", "bot:manage"]},
		{"id": "r-mint", "project": "*", "principals": ["minter"], "capabilities": ["bot:manage"]},
		{"id": "r-merge", "project": "*", "principals": ["group:onlookers"], "capabilities": ["forge:merge"]},
		{"id": "r-team", "project": "*", "principals": ["group:team"], "capabilities": ["agent:read"]},
		{"id": "r-all", "project": "*", "principals": ["*"], "capabilities": ["vocabulary:read"]}
	]
}`

func protectedEnv(t *testing.T, opts ...harness.EnvOption) func(name string) *harness.Client {
	t.Helper()
	env := harness.NewEnv(t, append(opts, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))...)
	t.Cleanup(func() { env.Cleanup(t) })
	as := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	st, raw, err := as("kazw").Do("POST", "/v1/policy/import", json.RawMessage(protectedPolicy), nil)
	if err != nil || st != http.StatusOK {
		t.Fatalf("import policy: %d %s %v", st, raw, err)
	}
	return as
}

// Only an admin (policy:operate) changes a protected template or instance, or the
// mark.
func TestProtectedTemplateAndInstance(t *testing.T) {
	as := protectedEnv(t)
	boss, dev, ops := as("boss"), as("dev"), as("ops")
	var tpl, prj, inst struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Protected bool   `json:"protected"`
	}
	steps := map[string]any{
		"steps": []map[string]any{
			{"id": "stp_p_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 0, "approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "r"}},
			{"id": "stp_p_done", "key": "done", "name": "Done", "type": "task", "position": 1},
		},
		"transitions": []map[string]any{{"id": "trn_p_go", "key": "go", "name": "Go", "from_step_id": "stp_p_gate", "to_step_id": "stp_p_done"}},
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "sudo"}, &tpl)
	expect(t, dev, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"}, &prj)
	tplPath := "/v1/templates/" + tpl.ID
	expect(t, dev, http.StatusOK, "PATCH", tplPath, steps, nil)
	newInstance := map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "sudo", "project_id": prj.ID}
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", newInstance, &inst)
	instPath := "/v1/instances/" + inst.ID

	mark, clear := map[string]any{"protected": true}, map[string]any{"protected": false}
	for _, path := range []string{tplPath, instPath} {
		// Unprotected objects change as before; the mark is for admins.
		expect(t, dev, http.StatusOK, "PATCH", path, map[string]any{"name": "sudo2"}, nil)
		expect(t, dev, http.StatusOK, "PATCH", path, clear, nil)
		for _, c := range []*harness.Client{dev, ops} {
			expect(t, c, http.StatusForbidden, "PATCH", path, mark, nil)
		}
		tpl.Protected = false
		expect(t, boss, http.StatusOK, "PATCH", path, mark, &tpl)
		if !tpl.Protected {
			t.Fatalf("%s is not marked", path)
		}
	}
	expect(t, dev, http.StatusForbidden, "POST", "/v1/templates", map[string]any{"name": "x", "protected": true}, nil)
	expect(t, dev, http.StatusForbidden, "POST", "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "x", "protected": true}, nil)
	expect(t, ops, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "x", "protected": true}, nil)
	expect(t, ops, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "x", "protected": true}, nil)

	for _, c := range []*harness.Client{dev} {
		for _, path := range []string{tplPath, instPath} {
			for _, body := range []map[string]any{clear, mark, {"name": "x"}, {"ui_config": map[string]any{"a": 1}}, {"protected": false, "name": "x"}} {
				expect(t, c, http.StatusForbidden, "PATCH", path, body, nil)
			}
			expect(t, c, http.StatusForbidden, "DELETE", path, nil, nil)
		}
		expect(t, c, http.StatusForbidden, "PATCH", tplPath, steps, nil)
		expect(t, c, http.StatusForbidden, "PATCH", instPath, map[string]any{"status": "paused"}, nil)
		expect(t, c, http.StatusForbidden, "PATCH", instPath, map[string]any{"team_id": "tm2"}, nil)
		// Deleting the project would take the instance out of it.
		expect(t, c, http.StatusForbidden, "DELETE", "/v1/projects/"+prj.ID, nil, nil)
	}
	for _, path := range []string{tplPath, instPath} {
		inst.Protected, inst.Name = false, ""
		expect(t, dev, http.StatusOK, "GET", path, nil, &inst)
		if !inst.Protected || inst.Name != "sudo2" {
			t.Errorf("%s = %+v after refused changes", path, inst)
		}
	}
	// Work goes on.
	expect(t, dev, http.StatusCreated, "POST", instPath+"/items", map[string]any{"title": "item"}, nil)

	// An admin changes them, also with config apply, which keeps the mark, and
	// clears it. So does a super admin.
	for _, path := range []string{tplPath, instPath} {
		st, raw, err := ops.DoWithHeaders("PATCH", path, map[string]string{"X-Flow-Config-Apply": "true"}, map[string]any{"name": "sudo2"}, nil)
		if err != nil || st != http.StatusOK {
			t.Errorf("config apply of %s = %d %s %v", path, st, raw, err)
		}
		inst.Protected = false
		expect(t, ops, http.StatusOK, "PATCH", path, map[string]any{"name": "sudo3"}, &inst)
		if !inst.Protected {
			t.Errorf("a change of %s cleared the mark", path)
		}
		expect(t, ops, http.StatusOK, "PATCH", path, clear, nil)
		expect(t, boss, http.StatusOK, "PATCH", path, mark, nil)
		expect(t, boss, http.StatusOK, "PATCH", path, clear, nil)
	}
}

// On the older routes too, an admin grants and revokes everything but being a
// super admin.
func TestAdmin_DirectRoutes(t *testing.T) {
	ops := protectedEnv(t)("ops")
	n := 0
	rule := func(project, principal, capability string) map[string]any {
		n++
		return map[string]any{"id": fmt.Sprintf("r-%d", n), "project": project, "principals": []string{principal}, "capabilities": []string{capability}}
	}
	// Refused: whatever makes somebody a super admin, or changes who is one.
	for _, r := range []map[string]any{rule("*", "eve", "*"), rule("*", "ops", "policy:super_admin"), rule("alpha", "eve", "policy:super_admin"), rule("*", "team:flow", "*")} {
		expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/rules", r, nil)
		expect(t, ops, http.StatusForbidden, "PATCH", "/v1/policy/rules/r-team", map[string]any{"project": r["project"], "capabilities": r["capabilities"]}, nil)
	}
	for _, change := range []map[string]any{{"description": "x"}, {"principals": []string{"group:admin", "ops"}}, {"capabilities": []string{"policy:operate"}}} {
		expect(t, ops, http.StatusForbidden, "PATCH", "/v1/policy/rules/r-admin", change, nil)
	}
	expect(t, ops, http.StatusForbidden, "DELETE", "/v1/policy/rules/r-admin", nil, nil)
	expect(t, ops, http.StatusForbidden, "POST", "/v1/policy/groups/admin/members", map[string]any{"principals": []string{"ops"}}, nil)
	expect(t, ops, http.StatusForbidden, "DELETE", "/v1/policy/groups/admin/members/boss", nil, nil)

	// Every other capability, for anyone.
	for _, r := range []map[string]any{
		rule("*", "eve", "policy:operate"), rule("*", "eve", "policy:read"), rule("*", "eve", "provider:manage"), rule("*", "eve", "audit:read"),
		rule("*", "eve", "worker_trace:read"), rule("*", "eve", "usage:read"), rule("*", "eve", "bot:manage"), rule("*", "eve", "forge:merge"),
		rule("*", "eve", "webhook:receive:sharkfin"), rule("*", "eve", "webhook:receive:combine"), rule("*", "eve", "schedule:write"), rule("*", "eve", "agent:schedule"),
		rule("*", "eve", "agent:wake"), rule("*", "eve", "runtime:agents:write"), rule("*", "eve", "settings:read"), rule("*", "eve", "settings:write"),
		rule("*", "eve", "worker_lease:read"), rule("*", "eve", "ceremony:request"), rule("*", "eve", "peer:intake"),
		rule("agent:agt-1", "eve", "agent_control:delegate_hold"), rule("agent:agt-1", "eve", "agent_control:delegate_release"),
		rule("team:tm_1", "eve", "provisioning:delegate_create"), rule("team:tm_1", "eve", "provisioning:delegate_cleanup"),
		rule("alpha", "eve", "*"), rule("alpha", "boss", "project:read"), rule("alpha", "bo*", "project:read"), rule("alpha", "group:admin", "project:read"),
		rule("alpha", "*", "bot:manage"), rule("alpha", "team:flow", "bot:manage"), rule("alpha", "ops", "project:read"), rule("alpha", "kazw", "project:read"),
	} {
		expect(t, ops, http.StatusCreated, "POST", "/v1/policy/rules", r, nil)
		expect(t, ops, http.StatusOK, "PATCH", fmt.Sprintf("/v1/policy/rules/%s", r["id"]), map[string]any{"description": "x"}, nil)
		expect(t, ops, http.StatusNoContent, "DELETE", fmt.Sprintf("/v1/policy/rules/%s", r["id"]), nil, nil)
	}
	for group, principal := range map[string]string{"onlookers": "eve", "team": "boss", "new": "ops"} {
		expect(t, ops, http.StatusOK, "POST", "/v1/policy/groups/"+group+"/members", map[string]any{"principals": []string{principal}}, nil)
	}
	expect(t, ops, http.StatusOK, "DELETE", "/v1/policy/groups/onlookers/members/olga", nil, nil)
	for _, id := range []string{"r-write", "r-merge", "r-all"} {
		expect(t, ops, http.StatusOK, "PATCH", "/v1/policy/rules/"+id, map[string]any{"description": "x"}, nil)
	}
}

// Without policy:operate, a key is only for a new identity without rights. With
// it, for anyone but a super admin.
func TestKeysForExistingIdentities(t *testing.T) {
	as := protectedEnv(t)
	boss, ops, minter := as("boss"), as("ops"), as("minter")
	key := func(principal string, groups ...string) map[string]any {
		return map[string]any{"name": "k", "principal": principal, "groups": groups}
	}
	var first struct {
		Key struct {
			ID string `json:"id"`
		} `json:"key"`
	}
	expect(t, minter, http.StatusCreated, "POST", "/v1/keys", key("fresh"), &first)
	expect(t, minter, http.StatusForbidden, "POST", "/v1/keys", key("fresh"), nil)
	expect(t, minter, http.StatusForbidden, "POST", "/v1/keys", key("Fresh"), nil)
	expect(t, minter, http.StatusNoContent, "DELETE", "/v1/keys/"+first.Key.ID, nil, nil)
	expect(t, minter, http.StatusForbidden, "POST", "/v1/keys", key("fresh"), nil)
	for _, body := range []map[string]any{key("dev"), key("olga"), key("ops"), key("bot_1"), key("new", "team"), key("new", "onlookers")} {
		expect(t, minter, http.StatusForbidden, "POST", "/v1/keys", body, nil)
		expect(t, ops, http.StatusCreated, "POST", "/v1/keys", body, nil)
	}
	expect(t, ops, http.StatusCreated, "POST", "/v1/keys", key("fresh"), nil)
	for _, body := range []map[string]any{key("boss"), key("kazw"), key("new", "admin")} {
		expect(t, minter, http.StatusForbidden, "POST", "/v1/keys", body, nil)
		expect(t, ops, http.StatusForbidden, "POST", "/v1/keys", body, nil)
		expect(t, boss, http.StatusCreated, "POST", "/v1/keys", body, nil)
	}
}

func mcpAs(t *testing.T, p *planEnv, name string) *harness.MCPClient {
	t.Helper()
	m := harness.NewMCPClient(p.env.Daemon.BaseURL()+"/mcp", p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	if err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestProtected_MCP(t *testing.T) {
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(protectedPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	p := setupPlan(t, "", harness.WithEnvPolicyFile(polPath), harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/instances/"+p.inst, map[string]any{"protected": true}, nil)
	move := map[string]any{"id": p.inst, "team_id": "tm_mcp"}
	if _, err := mcpAs(t, p, "dev").Call("update_instance", move); err == nil || !strings.Contains(err.Error(), "is protected") {
		t.Errorf("dev moved a protected instance: %v", err)
	}
	if _, err := mcpAs(t, p, "ops").Call("update_instance", move); err != nil {
		t.Errorf("an admin could not: %v", err)
	}
}
