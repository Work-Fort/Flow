// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type e2eBoard struct {
	TeamID    string `json:"team_id"`
	ProjectID string `json:"project_id"`
	Name      string `json:"name"`
}

func (p *planEnv) wantBoard(t *testing.T, team, project string) {
	t.Helper()
	var b e2eBoard
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst, nil, &b)
	if b.TeamID != team || b.ProjectID != project {
		t.Fatalf("instance is in team %q, project %q; want %q, %q", b.TeamID, b.ProjectID, team, project)
	}
}

func (p *planEnv) addProject(t *testing.T, name string) string {
	t.Helper()
	var prj struct {
		ID string `json:"id"`
	}
	expect(t, p.c, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, &prj)
	return prj.ID
}

func TestInstanceMove_REST(t *testing.T) {
	p := setupPlan(t, "")
	beta := p.addProject(t, "beta")
	path := "/v1/instances/" + p.inst
	tm := p.milestone(t, map[string]any{"key": "tm", "name": "TM", "scope_type": "team", "scope_id": "tm_plan"})
	pr := p.milestone(t, map[string]any{"key": "pr", "name": "PR", "scope_type": "project", "scope_id": p.project})
	w1 := p.item(t, map[string]any{"milestone_id": tm.ID})
	w2 := p.item(t, map[string]any{"milestone_id": pr.ID})

	// Nothing of a refused request is applied.
	var refused struct {
		Detail string `json:"detail"`
		Errors []struct {
			Value map[string]string `json:"value"`
		} `json:"errors"`
	}
	st, raw, err := p.c.Do("PATCH", path, map[string]any{"team_id": "tm_new", "project_id": "beta", "name": "moved"}, nil)
	if err != nil || st != http.StatusConflict {
		t.Fatalf("move with open items: status=%d body=%s err=%v", st, raw, err)
	}
	if err := json.Unmarshal(raw, &refused); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(refused.Detail, w1.ID) || !strings.Contains(refused.Detail, w2.ID) || len(refused.Errors) != 2 {
		t.Fatalf("refusal = %s", raw)
	}
	if v := refused.Errors[0].Value; v["item_id"] != w2.ID || v["milestone_id"] != pr.ID || v["milestone_key"] != "pr" {
		t.Fatalf("first blocking item = %v", v)
	}
	p.wantBoard(t, "tm_plan", p.project)

	expect(t, p.c, http.StatusBadRequest, "PATCH", path, map[string]any{"team_id": ""}, nil)
	expect(t, p.c, http.StatusBadRequest, "PATCH", path, map[string]any{"project_id": "nope"}, nil)
	for _, id := range []string{w1.ID, w2.ID} {
		expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+id, map[string]any{"milestone_id": ""}, nil)
	}
	var b e2eBoard
	expect(t, p.c, http.StatusOK, "PATCH", path, map[string]any{"team_id": "tm_new", "project_id": "beta", "name": "moved"}, &b)
	if b != (e2eBoard{TeamID: "tm_new", ProjectID: beta, Name: "moved"}) {
		t.Fatalf("moved instance = %+v", b)
	}
	// Other edits, and a move to where it already is, leave it there.
	expect(t, p.c, http.StatusOK, "PATCH", path, map[string]any{"name": "again"}, nil)
	expect(t, p.c, http.StatusOK, "PATCH", path, map[string]any{"team_id": "tm_new", "project_id": beta}, nil)
	p.wantBoard(t, "tm_new", beta)

	var audit struct {
		Events []struct {
			WorkflowID string `json:"workflow_id"`
			AgentID    string `json:"agent_id"`
			Project    string `json:"project"`
		} `json:"events"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/audit?event_type=instance_moved", nil, &audit)
	if len(audit.Events) != 1 {
		t.Fatalf("instance_moved events = %+v, want 1", audit.Events)
	}
	if e := audit.Events[0]; e.WorkflowID != p.inst || e.AgentID != "kazw" || e.Project != "beta" {
		t.Errorf("instance_moved event = %+v", e)
	}

	expect(t, p.c, http.StatusOK, "PATCH", path, map[string]any{"project_id": ""}, nil)
	p.wantBoard(t, "tm_new", "")
}

// TestInstanceMove_Policy checks that a move needs instance:write on both
// projects, and that the refusal names items only to who may read them.
func TestInstanceMove_Policy(t *testing.T) {
	p := setupPlan(t, "", harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	beta := p.addProject(t, "beta")
	rule := func(principal, project string, caps ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("alpha-dev", "alpha", "instance:read", "instance:write", "work_item:read"),
		rule("beta-dev", "beta", "instance:read", "instance:write"),
		rule("mover", "alpha", "instance:read", "instance:write"),
		rule("mover", "beta", "instance:read", "instance:write"),
	}}, nil)
	as := func(name string) *harness.Client {
		return harness.NewClient(p.env.Daemon.BaseURL(), p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	path := "/v1/instances/" + p.inst
	toBeta := map[string]any{"project_id": beta}
	expect(t, as("alpha-dev"), http.StatusForbidden, "PATCH", path, toBeta, nil)
	expect(t, as("alpha-dev"), http.StatusForbidden, "PATCH", path, map[string]any{"project_id": ""}, nil)
	expect(t, as("beta-dev"), http.StatusForbidden, "PATCH", path, toBeta, nil)
	m := harness.NewMCPClient(p.env.Daemon.BaseURL()+"/mcp", p.env.JWKS.SignJWTWithGroups("id-alpha-dev", "alpha-dev", "alpha-dev", nil))
	if err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Call("update_instance", map[string]any{"id": p.inst, "project_id": beta}); err == nil {
		t.Fatal("update_instance moved the instance to a project without instance:write")
	}
	p.wantBoard(t, "tm_plan", p.project)

	pr := p.milestone(t, map[string]any{"key": "pr", "name": "PR", "scope_type": "project", "scope_id": p.project})
	w := p.item(t, map[string]any{"milestone_id": pr.ID})
	st, raw, err := as("mover").Do("PATCH", path, toBeta, nil)
	if err != nil || st != http.StatusConflict || strings.Contains(string(raw), w.ID) || !strings.Contains(string(raw), "1 open item") {
		t.Fatalf("refusal without work_item:read: status=%d body=%s err=%v", st, raw, err)
	}
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+w.ID, map[string]any{"milestone_id": ""}, nil)
	expect(t, as("mover"), http.StatusOK, "PATCH", path, toBeta, nil)
	p.wantBoard(t, "tm_plan", beta)
}

func TestInstanceMove_MCPAndCLI(t *testing.T) {
	p := setupPlan(t, "")
	beta := p.addProject(t, "beta")
	m := harness.NewMCPClient(p.env.Daemon.BaseURL()+"/mcp", p.env.Daemon.SignJWT("svc", "mcp-agent", "MCP Agent", "service"))
	if err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Call("update_instance", map[string]any{"id": p.inst}); err == nil {
		t.Fatal("update_instance without a team or project succeeded")
	}
	tm := p.milestone(t, map[string]any{"key": "tm", "name": "TM", "scope_type": "team", "scope_id": "tm_plan"})
	w := p.item(t, map[string]any{"milestone_id": tm.ID})
	if _, err := m.Call("update_instance", map[string]any{"id": p.inst, "team_id": "tm_mcp"}); err == nil || !strings.Contains(err.Error(), w.ID) {
		t.Fatalf("update_instance with an open item: err = %v", err)
	}
	if _, err := m.Call("update_instance", map[string]any{"id": p.inst, "project_id": "beta"}); err != nil {
		t.Fatal(err)
	}
	p.wantBoard(t, "tm_plan", beta)

	dir := t.TempDir()
	tok := filepath.Join(dir, "tok")
	if err := os.WriteFile(tok, []byte(p.env.Daemon.SignJWT("usr-kazw", "kazw", "Kaz", "user")), 0o600); err != nil {
		t.Fatal(err)
	}
	flow := func(args ...string) (int, string) {
		t.Helper()
		code, out, errOut := runFlowCLI(t, p.env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
			[]string{"FLOW_URL=" + p.env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tok}, args...)
		return code, out + errOut
	}
	if code, out := flow("instances", "update", p.inst, "--team", "tm_cli"); code == 0 || !strings.Contains(out, w.ID) {
		t.Fatalf("move with an open item exited %d: %s", code, out)
	}
	if code, out := flow("items", "update", w.ID, "--clear-milestone"); code != 0 {
		t.Fatalf("clear milestone: %s", out)
	}
	if code, out := flow("instances", "update", p.inst, "--team", "tm_cli", "--project", ""); code != 0 {
		t.Fatalf("move: %s", out)
	}
	p.wantBoard(t, "tm_cli", "")
}
