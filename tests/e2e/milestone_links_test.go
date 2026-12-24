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

type e2eMilestoneLinks struct {
	Children []e2eMilestone `json:"children"`
	Parents  []e2eMilestone `json:"parents"`
}

func itemIDs(items []e2ePlanItem) []string {
	out := []string{}
	for _, w := range items {
		out = append(out, w.ID)
	}
	slices.Sort(out)
	return out
}

func sortedIDs(ids ...string) []string {
	slices.Sort(ids)
	return ids
}

// TestMilestones_LinksPolicy links an org GA milestone to milestones of two
// projects and checks the rollup and that links and items are shown only
// where the caller may read them: linking needs write on the parent and read
// on the child.
func TestMilestones_LinksPolicy(t *testing.T) {
	p := setupPlan(t, "", harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	var tmpl struct {
		TemplateID string `json:"template_id"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst, nil, &tmpl)
	var beta, betaInst struct {
		ID string `json:"id"`
	}
	expect(t, p.c, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &beta)
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": tmpl.TemplateID, "team_id": "tm_beta", "name": "beta-plan", "project_id": beta.ID,
	}, &betaInst)

	rule := func(principal, project string, caps ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("alpha-dev", "alpha", "work_item:read", "work_item:write", "instance:read"),
		rule("alpha-lead", "alpha", "work_item:read", "work_item:write", "instance:read"),
		rule("alpha-lead", "beta", "work_item:read"),
		rule("alpha-reader", "alpha", "work_item:read"),
		rule("planner", "*", "work_item:read", "work_item:write", "audit:read"),
	}}, nil)
	as := func(name string) *harness.Client {
		return harness.NewClient(p.env.Daemon.BaseURL(), p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	dev, lead, reader, planner := as("alpha-dev"), as("alpha-lead"), as("alpha-reader"), as("planner")

	ga := p.milestone(t, map[string]any{"key": "ga", "name": "GA", "scope_type": "org", "status": "active"})
	wa := p.milestone(t, map[string]any{"key": "ga", "name": "Alpha GA", "scope_type": "project", "scope_id": p.project, "status": "active"})
	wb := p.milestone(t, map[string]any{"key": "ga", "name": "Beta GA", "scope_type": "project", "scope_id": beta.ID, "status": "active"})
	g1 := p.item(t, map[string]any{"title": "org", "milestone_id": ga.ID})
	a1 := p.item(t, map[string]any{"title": "alpha", "milestone_id": wa.ID})
	var b1 e2ePlanItem
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances/"+betaInst.ID+"/items", map[string]any{"title": "beta", "milestone_id": wb.ID}, &b1)

	link := func(c *harness.Client, status int, parent, child string) {
		t.Helper()
		expect(t, c, status, "POST", "/v1/milestones/"+parent+"/links", map[string]any{"child_milestone_id": child}, nil)
	}
	// Write on the parent and read on the child are both needed.
	link(dev, http.StatusForbidden, ga.ID, wa.ID)      // no write on the org milestone
	link(dev, http.StatusForbidden, wa.ID, wb.ID)      // no read on beta
	link(reader, http.StatusForbidden, wa.ID, wb.ID)   // no write on alpha
	link(lead, http.StatusCreated, wa.ID, wb.ID)       // write alpha, read beta
	link(lead, http.StatusConflict, wa.ID, wb.ID)      // already linked
	link(planner, http.StatusBadRequest, wb.ID, wa.ID) // cycle
	link(planner, http.StatusBadRequest, ga.ID, ga.ID) // self
	link(planner, http.StatusNotFound, ga.ID, "mst_missing")
	link(planner, http.StatusCreated, ga.ID, wa.ID)
	link(planner, http.StatusCreated, ga.ID, wb.ID) // diamond: wb below ga and wa

	var links e2eMilestoneLinks
	expect(t, planner, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/links", nil, &links)
	if got := [2][]string{keysOf(links.Parents), keysOf(links.Children)}; got[0][0] != "ga" || len(got[0]) != 1 || len(got[1]) != 1 || links.Children[0].ID != wb.ID {
		t.Fatalf("planner wa links = %+v", links)
	}
	// alpha-reader reads wa and the org milestone, but not beta's.
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/links", nil, &links)
	if len(links.Parents) != 1 || links.Parents[0].ID != ga.ID || len(links.Children) != 0 {
		t.Fatalf("reader wa links = %+v", links)
	}
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+ga.ID+"/links", nil, &links)
	if len(links.Parents) != 0 || len(links.Children) != 1 || links.Children[0].ID != wa.ID {
		t.Fatalf("reader ga links = %+v", links)
	}
	expect(t, lead, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/links", nil, &links)
	if len(links.Parents) != 1 || links.Parents[0].ID != ga.ID || len(links.Children) != 1 || links.Children[0].ID != wb.ID {
		t.Fatalf("lead wa links = %+v", links)
	}

	var items []e2ePlanItem
	expect(t, planner, http.StatusOK, "GET", "/v1/milestones/"+ga.ID+"/items", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, sortedIDs(g1.ID, a1.ID, b1.ID)) {
		t.Fatalf("ga rollup = %v", got)
	}
	expect(t, planner, http.StatusOK, "GET", "/v1/milestones/"+ga.ID+"/items?include_linked=false", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, []string{g1.ID}) {
		t.Fatalf("ga direct = %v", got)
	}
	// Items are filtered by the caller's read on each item's project.
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/items", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, []string{a1.ID}) {
		t.Fatalf("reader wa rollup = %v", got)
	}
	expect(t, reader, http.StatusOK, "GET", "/v1/milestones/"+ga.ID+"/items", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, sortedIDs(g1.ID, a1.ID)) {
		t.Fatalf("reader ga rollup = %v", got)
	}
	expect(t, lead, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/items", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, sortedIDs(a1.ID, b1.ID)) {
		t.Fatalf("lead wa rollup = %v", got)
	}

	expect(t, reader, http.StatusForbidden, "DELETE", "/v1/milestones/"+wa.ID+"/links/"+wb.ID, nil, nil)
	expect(t, lead, http.StatusNoContent, "DELETE", "/v1/milestones/"+wa.ID+"/links/"+wb.ID, nil, nil)
	expect(t, lead, http.StatusNotFound, "DELETE", "/v1/milestones/"+wa.ID+"/links/"+wb.ID, nil, nil)
	expect(t, lead, http.StatusOK, "GET", "/v1/milestones/"+wa.ID+"/items", nil, &items)
	if got := itemIDs(items); !slices.Equal(got, []string{a1.ID}) {
		t.Fatalf("lead wa rollup after unlink = %v", got)
	}

	for _, ty := range []string{"milestone_linked", "milestone_unlinked"} {
		var audit struct {
			Events []struct {
				Type string `json:"type"`
			} `json:"events"`
		}
		expect(t, planner, http.StatusOK, "GET", "/v1/audit?event_type="+ty, nil, &audit)
		if len(audit.Events) == 0 {
			t.Errorf("no %s audit events", ty)
		}
	}
}

func TestMilestones_LinksMCPAndCLI(t *testing.T) {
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
	ga := p.milestone(t, map[string]any{"key": "ga", "name": "GA", "scope_type": "org", "status": "active"})
	wa := p.milestone(t, map[string]any{"key": "wa", "name": "WA", "scope_type": "project", "scope_id": p.project, "status": "active"})
	tm := p.milestone(t, map[string]any{"key": "tm", "name": "TM", "scope_type": "team", "scope_id": "tm_plan"})
	g1 := p.item(t, map[string]any{"milestone_id": ga.ID})
	a1 := p.item(t, map[string]any{"milestone_id": wa.ID})
	t1 := p.item(t, map[string]any{"milestone_id": tm.ID})

	var links e2eMilestoneLinks
	call("link_milestone", map[string]any{"milestone_id": ga.ID, "child_milestone_id": wa.ID}, &links)
	if len(links.Children) != 1 || links.Children[0].ID != wa.ID {
		t.Fatalf("link_milestone = %+v", links)
	}
	if _, err := m.Call("link_milestone", map[string]any{"milestone_id": wa.ID, "child_milestone_id": ga.ID}); err == nil {
		t.Fatal("link_milestone closing a cycle succeeded")
	}
	call("list_milestone_links", map[string]any{"milestone_id": wa.ID}, &links)
	if len(links.Parents) != 1 || links.Parents[0].ID != ga.ID {
		t.Fatalf("list_milestone_links = %+v", links)
	}
	var items []e2ePlanItem
	call("list_milestone_items", map[string]any{"milestone_id": ga.ID}, &items)
	if got := itemIDs(items); !slices.Equal(got, sortedIDs(g1.ID, a1.ID)) {
		t.Fatalf("list_milestone_items = %v", got)
	}
	call("list_milestone_items", map[string]any{"milestone_id": ga.ID, "include_linked": false}, &items)
	if got := itemIDs(items); !slices.Equal(got, []string{g1.ID}) {
		t.Fatalf("list_milestone_items direct = %v", got)
	}
	call("unlink_milestone", map[string]any{"milestone_id": ga.ID, "child_milestone_id": wa.ID}, &links)
	if len(links.Children) != 0 {
		t.Fatalf("unlink_milestone = %+v", links)
	}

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
	flow("milestones", "link", ga.ID, tm.ID)
	if out := flow("milestones", "links", tm.ID); !strings.Contains(out, ga.ID) {
		t.Fatalf("links = %s", out)
	}
	if out := flow("milestones", "items", ga.ID); !strings.Contains(out, g1.ID) || !strings.Contains(out, t1.ID) {
		t.Fatalf("items = %s", out)
	}
	if out := flow("milestones", "items", ga.ID, "--direct"); !strings.Contains(out, g1.ID) || strings.Contains(out, t1.ID) {
		t.Fatalf("items --direct = %s", out)
	}
	flow("milestones", "unlink", ga.ID, tm.ID)
	if out := flow("milestones", "items", ga.ID); strings.Contains(out, t1.ID) {
		t.Fatalf("items after unlink = %s", out)
	}
}
