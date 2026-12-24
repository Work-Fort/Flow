// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type e2eMilestone struct {
	ID        string `json:"id"`
	Key       string `json:"key"`
	Status    string `json:"status"`
	Position  int    `json:"position"`
	ScopeType string `json:"scope_type"`
	ScopeID   string `json:"scope_id"`
}

type e2ePlanItem struct {
	ID            string `json:"id"`
	MilestoneID   string `json:"milestone_id"`
	Bucket        string `json:"bucket"`
	Rank          int64  `json:"rank"`
	Horizon       string `json:"horizon"`
	CurrentStepID string `json:"current_step_id"`
}

// planEnv is a daemon with a project, an instance bound to it (team tm_plan)
// and a template: triage --start--> in_progress --finish--> done, where
// finish is guarded by guard.
type planEnv struct {
	env     *harness.Env
	c       *harness.Client
	project string
	inst    string
}

func setupPlan(t *testing.T, guard string, opts ...harness.EnvOption) *planEnv {
	t.Helper()
	env := harness.NewEnv(t, opts...)
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-kazw", "kazw", "Kaz", "user"))
	var tmpl, prj, inst struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "plan-tmpl"}, &tmpl)
	expect(t, c, http.StatusOK, "PATCH", "/v1/templates/"+tmpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_pl_triage", "key": "triage", "name": "Triage", "type": "task", "position": 0},
			{"id": "stp_pl_work", "key": "in_progress", "name": "In Progress", "type": "task", "position": 1},
			{"id": "stp_pl_done", "key": "done", "name": "Done", "type": "task", "position": 2},
		},
		"transitions": []map[string]any{
			{"id": "trn_pl_start", "key": "start", "name": "Start", "from_step_id": "stp_pl_triage", "to_step_id": "stp_pl_work"},
			{"id": "trn_pl_finish", "key": "finish", "name": "Finish", "from_step_id": "stp_pl_work", "to_step_id": "stp_pl_done", "guard": guard},
		},
	}, nil)
	expect(t, c, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "alpha", "channel_name": "#alpha"}, &prj)
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": tmpl.ID, "team_id": "tm_plan", "name": "plan", "project_id": prj.ID,
	}, &inst)
	return &planEnv{env: env, c: c, project: prj.ID, inst: inst.ID}
}

func (p *planEnv) milestone(t *testing.T, body map[string]any) e2eMilestone {
	t.Helper()
	var m e2eMilestone
	expect(t, p.c, http.StatusCreated, "POST", "/v1/milestones", body, &m)
	return m
}

func (p *planEnv) item(t *testing.T, body map[string]any) e2ePlanItem {
	t.Helper()
	if body["title"] == nil {
		body["title"] = "item"
	}
	var w e2ePlanItem
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances/"+p.inst+"/items", body, &w)
	return w
}

func (p *planEnv) list(t *testing.T, query string) []string {
	t.Helper()
	var items []e2ePlanItem
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst+"/items"+query, nil, &items)
	ids := []string{}
	for _, w := range items {
		ids = append(ids, w.ID+"@"+w.Horizon)
	}
	return ids
}

func keysOf(list []e2eMilestone) []string {
	out := []string{}
	for _, m := range list {
		out = append(out, m.Key)
	}
	return out
}

func TestMilestones_RESTLifecycle(t *testing.T) {
	p := setupPlan(t, `item.milestone_position == 1 && item.milestone_status == "active"`)
	prj := map[string]any{"scope_type": "project", "scope_id": "alpha"} // key works as scope_id
	with := func(extra map[string]any) map[string]any {
		out := map[string]any{}
		for k, v := range prj {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	m1 := p.milestone(t, with(map[string]any{"key": "m1", "name": "M1", "status": "active"}))
	m2 := p.milestone(t, with(map[string]any{"key": "m2", "name": "M2", "status": "active"}))
	m3 := p.milestone(t, with(map[string]any{"key": "m3", "name": "M3"}))
	m4 := p.milestone(t, with(map[string]any{"key": "m4", "name": "M4"}))
	if m1.ScopeID != p.project || m2.Position != 2 || m3.Status != "planned" || m3.Position != 1 {
		t.Fatalf("created %+v %+v %+v", m1, m2, m3)
	}
	org := p.milestone(t, map[string]any{"key": "o", "name": "Org", "scope_type": "org"})
	if org.ScopeID != "default" {
		t.Fatalf("org scope_id = %q", org.ScopeID)
	}
	st, body, _ := p.c.PostJSON("/v1/milestones", with(map[string]any{"key": "m1", "name": "dup"}), nil)
	if st != http.StatusConflict {
		t.Fatalf("duplicate key: %d %s", st, body)
	}

	// Activate m4 at #1 (no demotion), then reorder the active milestones.
	var act e2eMilestone
	expect(t, p.c, http.StatusOK, "POST", "/v1/milestones/"+m4.ID+"/activate", map[string]any{"position": 1}, &act)
	var list []e2eMilestone
	expect(t, p.c, http.StatusOK, "GET", "/v1/milestones?scope_type=project&scope_id="+p.project+"&status=active", nil, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"m4", "m1", "m2"}) {
		t.Fatalf("active = %v", got)
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/milestones/reorder", map[string]any{
		"scope_type": "project", "scope_id": p.project, "milestone_ids": []string{m1.ID, m2.ID, m4.ID},
	}, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"m1", "m2", "m4"}) {
		t.Fatalf("reordered = %v", got)
	}

	// Items: planning fields, scope validation, icebox invariant.
	a := p.item(t, map[string]any{"milestone_id": m1.ID})
	b := p.item(t, map[string]any{"milestone_id": m1.ID})
	c := p.item(t, map[string]any{"milestone_id": m1.ID, "before_item_id": a.ID})
	inM2 := p.item(t, map[string]any{"milestone_id": m2.ID})
	inM3 := p.item(t, map[string]any{"milestone_id": m3.ID})
	un := p.item(t, map[string]any{})
	ice := p.item(t, map[string]any{"bucket": "icebox"})
	if a.Bucket != "backlog" || a.Rank <= 0 || c.Rank >= a.Rank {
		t.Fatalf("ranks: a=%+v c=%+v", a, c)
	}
	st, body, _ = p.c.PostJSON("/v1/instances/"+p.inst+"/items", map[string]any{"title": "x", "milestone_id": m1.ID, "bucket": "icebox"}, nil)
	if st != http.StatusBadRequest {
		t.Fatalf("milestone+icebox: %d %s", st, body)
	}
	team := p.milestone(t, map[string]any{"key": "t", "name": "Other team", "scope_type": "team", "scope_id": "tm_other"})
	st, body, _ = p.c.PostJSON("/v1/instances/"+p.inst+"/items", map[string]any{"title": "x", "milestone_id": team.ID}, nil)
	if st != http.StatusBadRequest || !strings.Contains(string(body), "team") {
		t.Fatalf("wrong team: %d %s", st, body)
	}

	want := []string{c.ID + "@active", a.ID + "@active", b.ID + "@active", inM2.ID + "@active", inM3.ID + "@planned", un.ID + "@unassigned"}
	if got := p.list(t, ""); !slices.Equal(got, want) {
		t.Fatalf("stack = %v\nwant    %v", got, want)
	}
	if got := p.list(t, "?include_icebox=true"); !slices.Equal(got, append(slices.Clone(want), ice.ID+"@icebox")) {
		t.Fatalf("with icebox = %v", got)
	}
	if got := p.list(t, "?horizon=active"); len(got) != 4 {
		t.Fatalf("active horizon = %v", got)
	}
	if got := p.list(t, "?horizon=icebox"); !slices.Equal(got, []string{ice.ID + "@icebox"}) {
		t.Fatalf("icebox horizon = %v", got)
	}

	// Patch: move after, icebox clears milestone, milestone clears icebox.
	var w e2ePlanItem
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+c.ID, map[string]any{"after_item_id": b.ID}, &w)
	if got := p.list(t, "?milestone_id="+m1.ID); !slices.Equal(got, []string{a.ID + "@active", b.ID + "@active", c.ID + "@active"}) {
		t.Fatalf("after move = %v", got)
	}
	w = e2ePlanItem{}
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+b.ID, map[string]any{"bucket": "icebox"}, &w)
	if w.Bucket != "icebox" || w.MilestoneID != "" {
		t.Fatalf("iceboxed = %+v", w)
	}

	// Icebox start guard: 422 until un-iceboxed.
	st, body, _ = p.c.PostJSON("/v1/items/"+b.ID+"/transition", map[string]any{"transition_id": "start"}, nil)
	if st != http.StatusUnprocessableEntity || !strings.Contains(string(body), "icebox") {
		t.Fatalf("start iceboxed: %d %s", st, body)
	}
	w = e2ePlanItem{}
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+b.ID, map[string]any{"milestone_id": m2.ID}, &w)
	if w.Bucket != "backlog" || w.MilestoneID != m2.ID {
		t.Fatalf("un-iceboxed = %+v", w)
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/items/"+b.ID+"/transition", map[string]any{"transition_id": "start"}, nil)
	// Below the cutline may start too.
	expect(t, p.c, http.StatusOK, "POST", "/v1/items/"+un.ID+"/transition", map[string]any{"transition_id": "start"}, nil)

	// CEL guard on milestone_position: only #1 may finish.
	expect(t, p.c, http.StatusOK, "POST", "/v1/items/"+a.ID+"/transition", map[string]any{"transition_id": "start"}, nil)
	expect(t, p.c, http.StatusOK, "POST", "/v1/items/"+a.ID+"/transition", map[string]any{"transition_id": "finish"}, nil)
	st, body, _ = p.c.PostJSON("/v1/items/"+b.ID+"/transition", map[string]any{"transition_id": "finish"}, nil)
	if st != http.StatusUnprocessableEntity {
		t.Fatalf("finish in #2: %d %s", st, body)
	}

	// Complete m1: open c carries to the top of m2; finished a stays.
	var res struct {
		Milestone            e2eMilestone `json:"milestone"`
		CarryOverMilestoneID string       `json:"carry_over_milestone_id"`
		CarriedItems         int          `json:"carried_items"`
		PromotedMilestoneID  string       `json:"promoted_milestone_id"`
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/milestones/"+m1.ID+"/complete", map[string]any{}, &res)
	if res.Milestone.Status != "completed" || res.CarryOverMilestoneID != m2.ID || res.CarriedItems != 1 || res.PromotedMilestoneID != "" {
		t.Fatalf("complete = %+v", res)
	}
	var items []e2ePlanItem
	expect(t, p.c, http.StatusOK, "GET", "/v1/milestones/"+m2.ID+"/items", nil, &items)
	if len(items) != 3 || items[0].ID != c.ID {
		t.Fatalf("m2 items = %+v", items)
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/milestones?scope_type=project&scope_id="+p.project+"&status=active", nil, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"m2", "m4"}) || list[0].Position != 1 {
		t.Fatalf("active after complete = %+v", list)
	}
	// Now b's milestone is #1: the guard lets it finish.
	expect(t, p.c, http.StatusOK, "POST", "/v1/items/"+b.ID+"/transition", map[string]any{"transition_id": "finish"}, nil)

	// promote_next=true promotes m3 even though m4 stays active.
	expect(t, p.c, http.StatusOK, "POST", "/v1/milestones/"+m2.ID+"/complete", map[string]any{"promote_next": true}, &res)
	if res.PromotedMilestoneID != m3.ID || res.CarryOverMilestoneID != m4.ID {
		t.Fatalf("complete m2 = %+v", res)
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/milestones?scope_type=project&scope_id="+p.project, nil, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"m4", "m3", "m2", "m1"}) {
		t.Fatalf("all after complete = %v", got)
	}

	// Patch and delete.
	var upd e2eMilestone
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/milestones/"+m3.ID, map[string]any{"name": "Renamed", "key": "m3b"}, &upd)
	if upd.Key != "m3b" {
		t.Fatalf("updated = %+v", upd)
	}
	expect(t, p.c, http.StatusNoContent, "DELETE", "/v1/milestones/"+m4.ID, nil, nil)
	expect(t, p.c, http.StatusNotFound, "GET", "/v1/milestones/"+m4.ID, nil, nil)
	expect(t, p.c, http.StatusOK, "GET", "/v1/milestones?scope_type=project&scope_id="+p.project+"&status=active", nil, &list)
	if len(list) != 1 || list[0].Key != "m3b" || list[0].Position != 1 {
		t.Fatalf("active after delete = %+v", list)
	}

	// Audit trail.
	var audit struct {
		Events []struct {
			Type    string          `json:"type"`
			Project string          `json:"project"`
			Payload json.RawMessage `json:"payload"`
		} `json:"events"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/audit?event_type=milestone_completed", nil, &audit)
	if len(audit.Events) != 2 || audit.Events[0].Project != "alpha" {
		t.Errorf("milestone_completed events = %+v", audit.Events)
	}
}

func TestMilestones_MCPTools(t *testing.T) {
	p := setupPlan(t, "")
	m := harness.NewMCPClient(p.env.Daemon.BaseURL()+"/mcp", p.env.Daemon.SignJWT("svc", "mcp-agent", "MCP Agent", "service"))
	if err := m.Initialize(); err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		text, err := m.Call(tool, args)
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		if out != nil {
			if err := json.Unmarshal([]byte(text), out); err != nil {
				t.Fatalf("%s: %v (%s)", tool, err, text)
			}
		}
	}
	var a, b, c e2eMilestone
	call("create_milestone", map[string]any{"key": "a", "name": "A", "scope_type": "team", "scope_id": "tm_plan", "status": "active"}, &a)
	call("create_milestone", map[string]any{"key": "b", "name": "B", "scope_type": "team", "scope_id": "tm_plan"}, &b)
	call("create_milestone", map[string]any{"key": "c", "name": "C", "scope_type": "team", "scope_id": "tm_plan"}, &c)
	call("activate_milestone", map[string]any{"milestone_id": c.ID, "position": 1}, nil)
	var list []e2eMilestone
	call("reorder_milestones", map[string]any{"scope_type": "team", "scope_id": "tm_plan", "milestone_ids": []string{a.ID, c.ID}}, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"a", "c"}) {
		t.Fatalf("reordered = %v", got)
	}
	call("list_milestones", map[string]any{"scope_type": "team", "scope_id": "tm_plan"}, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"a", "c", "b"}) {
		t.Fatalf("listed = %v", got)
	}

	var w1, w2, w3 e2ePlanItem
	call("create_work_item", map[string]any{"instance_id": p.inst, "title": "one", "milestone_id": a.ID}, &w1)
	call("create_work_item", map[string]any{"instance_id": p.inst, "title": "two", "milestone_id": a.ID, "before_item_id": w1.ID}, &w2)
	call("create_work_item", map[string]any{"instance_id": p.inst, "title": "ice", "bucket": "icebox"}, &w3)
	// A bad neighbour fails the create without leaving an item behind.
	if _, err := m.Call("create_work_item", map[string]any{"instance_id": p.inst, "title": "orphan", "after_item_id": "wi_missing"}); err == nil {
		t.Fatal("create_work_item with a missing neighbour succeeded")
	}
	var items []e2ePlanItem
	call("list_work_items", map[string]any{"instance_id": p.inst, "horizon": "all"}, &items)
	if len(items) != 3 {
		t.Fatalf("items after failed create = %+v", items)
	}
	call("list_work_items", map[string]any{"instance_id": p.inst, "horizon": "active"}, &items)
	if len(items) != 2 || items[0].ID != w2.ID || items[1].ID != w1.ID {
		t.Fatalf("active items = %+v", items)
	}
	call("list_work_items", map[string]any{"instance_id": p.inst, "include_icebox": true}, &items)
	if len(items) != 3 || items[2].ID != w3.ID || items[2].Horizon != "icebox" {
		t.Fatalf("all items = %+v", items)
	}
	var res struct {
		CarryOverMilestoneID string `json:"carry_over_milestone_id"`
		CarriedItems         int    `json:"carried_items"`
		PromotedMilestoneID  string `json:"promoted_milestone_id"`
	}
	call("complete_milestone", map[string]any{"milestone_id": a.ID, "promote_next": false}, &res)
	if res.CarryOverMilestoneID != c.ID || res.CarriedItems != 2 || res.PromotedMilestoneID != "" {
		t.Fatalf("complete = %+v", res)
	}
}

func TestMilestones_CLI(t *testing.T) {
	p := setupPlan(t, "")
	dir := t.TempDir()
	tok := filepath.Join(dir, "tok")
	if err := os.WriteFile(tok, []byte(p.env.Daemon.SignJWT("usr-kazw", "kazw", "Kaz", "user")), 0o600); err != nil {
		t.Fatal(err)
	}
	flow := func(args ...string) string {
		t.Helper()
		code, out, errOut := runFlowCLI(t, p.env.Daemon.Binary(), dir, filepath.Join(dir, "xdg"),
			[]string{"FLOW_URL=" + p.env.Daemon.BaseURL(), "FLOW_TOKEN_FILE=" + tok}, args...)
		if code != 0 {
			t.Fatalf("flow %v exited %d: %s%s", args, code, out, errOut)
		}
		return out
	}
	id := func(jsonOut string) string {
		var v struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(jsonOut), &v); err != nil {
			t.Fatalf("decode %q: %v", jsonOut, err)
		}
		return v.ID
	}
	m1 := id(flow("milestones", "create", "m1", "--scope-id", "alpha", "--active", "--json"))
	m2 := id(flow("milestones", "create", "m2", "--scope-id", "alpha", "--json"))
	flow("milestones", "activate", m2, "--position", "1")
	flow("milestones", "reorder", m1, m2, "--scope-id", "alpha")
	if out := flow("milestones", "list", "--scope", "project", "--scope-id", "alpha"); !strings.Contains(out, "m1") || strings.Index(out, "m1") > strings.Index(out, "m2") {
		t.Fatalf("list = %s", out)
	}
	w1 := id(flow("items", "create", p.inst, "--title", "one", "--milestone", m1, "--json"))
	w2 := id(flow("items", "create", p.inst, "--title", "two", "--milestone", m2, "--json"))
	w3 := id(flow("items", "create", p.inst, "--title", "three", "--json"))
	flow("items", "update", w3, "--icebox")
	out := flow("items", "list", p.inst, "--include-icebox")
	if !strings.Contains(out, "-- active cutline --") || strings.Index(out, w1) > strings.Index(out, w2) || !strings.Contains(out, "icebox") {
		t.Fatalf("items list = %s", out)
	}
	flow("items", "update", w3, "--unicebox", "--milestone", m1, "--before", w1)
	if out := flow("milestones", "items", m1); strings.Index(out, w3) > strings.Index(out, w1) {
		t.Fatalf("milestone items = %s", out)
	}
	if out := flow("items", "list", p.inst, "--active"); !strings.Contains(out, w2) || !strings.Contains(out, w3) {
		t.Fatalf("active items = %s", out)
	}
	if out := flow("milestones", "complete", m1); !strings.Contains(out, "carried 2 open item(s) to "+m2) {
		t.Fatalf("complete = %s", out)
	}
	flow("milestones", "update", m2, "--name", "Second")
	flow("milestones", "delete", m2)
	if out := flow("items", "list", p.inst, "--horizon", "unassigned"); !strings.Contains(out, w1) || !strings.Contains(out, w2) {
		t.Fatalf("unassigned after delete = %s", out)
	}
}

// TestMilestones_Policy: project milestones need work_item rights on their
// project; changing team and org milestones needs them on "*", and reading org
// milestones needs work_item:read on any project.
func TestMilestones_Policy(t *testing.T) {
	p := setupPlan(t, "", harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	rule := func(principal, project string, caps ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("alpha-dev", "alpha", "work_item:read", "work_item:write", "instance:read"),
		rule("alpha-reader", "alpha", "work_item:read"),
		rule("planner", "*", "work_item:read", "work_item:write"),
	}}, nil)
	as := func(name string) *harness.Client {
		return harness.NewClient(p.env.Daemon.BaseURL(), p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	dev, reader, planner := as("alpha-dev"), as("alpha-reader"), as("planner")

	var prjM, orgM e2eMilestone
	expect(t, dev, http.StatusCreated, "POST", "/v1/milestones", map[string]any{"key": "p", "name": "P", "scope_type": "project", "scope_id": p.project}, &prjM)
	expect(t, dev, http.StatusForbidden, "POST", "/v1/milestones", map[string]any{"key": "t", "name": "T", "scope_type": "team", "scope_id": "tm_plan"}, nil)
	expect(t, dev, http.StatusForbidden, "POST", "/v1/milestones", map[string]any{"key": "o", "name": "O", "scope_type": "org"}, nil)
	expect(t, reader, http.StatusForbidden, "POST", "/v1/milestones", map[string]any{"key": "p2", "name": "P", "scope_type": "project", "scope_id": p.project}, nil)
	expect(t, planner, http.StatusCreated, "POST", "/v1/milestones", map[string]any{"key": "o", "name": "O", "scope_type": "org", "status": "active"}, &orgM)

	var list []e2eMilestone
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones", nil, &list)
	if got := keysOf(list); !slices.Equal(got, []string{"o", "p"}) {
		t.Fatalf("reader sees %v", got)
	}
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+prjM.ID, nil, nil)
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+orgM.ID, nil, nil)
	expect(t, as("nobody"), http.StatusForbidden, "GET", "/v1/milestones/"+orgM.ID, nil, nil)
	expect(t, as("nobody"), http.StatusForbidden, "GET", "/v1/milestones?scope_type=org", nil, nil)
	expect(t, reader, http.StatusForbidden, "POST", "/v1/milestones/"+prjM.ID+"/activate", map[string]any{}, nil)
	expect(t, dev, http.StatusOK, "POST", "/v1/milestones/"+prjM.ID+"/activate", map[string]any{}, nil)
	expect(t, dev, http.StatusForbidden, "POST", "/v1/milestones/"+orgM.ID+"/complete", map[string]any{}, nil)
	expect(t, dev, http.StatusForbidden, "POST", "/v1/milestones/reorder", map[string]any{"scope_type": "org", "milestone_ids": []string{orgM.ID}}, nil)
	expect(t, planner, http.StatusOK, "POST", "/v1/milestones/reorder", map[string]any{"scope_type": "org", "milestone_ids": []string{orgM.ID}}, nil)
	// Planning an item in an org milestone is an item write.
	var w e2ePlanItem
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances/"+p.inst+"/items", map[string]any{"title": "x", "milestone_id": orgM.ID}, &w)
	if w.MilestoneID != orgM.ID {
		t.Fatalf("item = %+v", w)
	}
	expect(t, planner, http.StatusOK, "POST", "/v1/milestones/"+orgM.ID+"/complete", map[string]any{"carry_over_milestone_id": prjM.ID}, nil)
}

// TestMilestones_AtomicPlacement checks that an invalid placement on item
// create or patch changes nothing, and that unassigned items cannot be
// placed next to another instance's items.
func TestMilestones_AtomicPlacement(t *testing.T) {
	p := setupPlan(t, "")
	var prj2, inst2 struct {
		ID string `json:"id"`
	}
	var inst1 struct {
		TemplateID string `json:"template_id"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst, nil, &inst1)
	expect(t, p.c, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &prj2)
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": inst1.TemplateID, "team_id": "tm_plan", "name": "plan2", "project_id": prj2.ID,
	}, &inst2)
	var foreign e2ePlanItem
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances/"+inst2.ID+"/items", map[string]any{"title": "foreign"}, &foreign)
	a := p.item(t, map[string]any{"title": "a"})
	other := p.milestone(t, map[string]any{"key": "other", "name": "Other", "scope_type": "project", "scope_id": prj2.ID})

	rejected := func(method, path string, body map[string]any) {
		t.Helper()
		st, raw, err := p.c.Do(method, path, body, nil)
		if err != nil || (st != http.StatusBadRequest && st != http.StatusUnprocessableEntity) {
			t.Fatalf("%s %s %v: status=%d body=%s err=%v, want 400/422", method, path, body, st, raw, err)
		}
	}
	for _, body := range []map[string]any{
		{"title": "orphan", "after_item_id": "wi_missing"},
		{"title": "orphan", "before_item_id": foreign.ID},
		{"title": "orphan", "after_item_id": foreign.ID},
	} {
		rejected("POST", "/v1/instances/"+p.inst+"/items", body)
	}
	if got := p.list(t, "?horizon=all"); !slices.Equal(got, []string{a.ID + "@unassigned"}) {
		t.Fatalf("items after failed creates = %v", got)
	}

	type full struct {
		Title       string `json:"title"`
		MilestoneID string `json:"milestone_id"`
		Rank        int64  `json:"rank"`
		UpdatedAt   string `json:"updated_at"`
	}
	var before full
	expect(t, p.c, http.StatusOK, "GET", "/v1/items/"+a.ID, nil, &before)
	for _, body := range []map[string]any{
		{"title": "changed", "milestone_id": "mst_none"},
		{"title": "changed", "milestone_id": other.ID},
		{"title": "changed", "before_item_id": foreign.ID},
		{"title": "changed", "after_item_id": "wi_missing"},
	} {
		rejected("PATCH", "/v1/items/"+a.ID, body)
		var now full
		expect(t, p.c, http.StatusOK, "GET", "/v1/items/"+a.ID, nil, &now)
		if now != before {
			t.Fatalf("failed patch %v changed the item: %+v, was %+v", body, now, before)
		}
	}
	// The failed patches left expected_updated_at valid.
	var after full
	expect(t, p.c, http.StatusOK, "PATCH", "/v1/items/"+a.ID, map[string]any{"title": "changed", "expected_updated_at": before.UpdatedAt}, &after)
	if after.Title != "changed" {
		t.Fatalf("patched = %+v", after)
	}
	var foreignNow e2ePlanItem
	expect(t, p.c, http.StatusOK, "GET", "/v1/items/"+foreign.ID, nil, &foreignNow)
	if foreignNow.Rank != foreign.Rank {
		t.Fatalf("foreign rank %d -> %d", foreign.Rank, foreignNow.Rank)
	}
}
