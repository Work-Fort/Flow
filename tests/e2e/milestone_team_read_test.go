// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestMilestones_TeamRead checks who reads team milestones: members of the team
// in Hive's directory and readers of one of its projects, but nobody through an
// instance's team_id or a rule for some instances. Items stay filtered one by
// one, and writing still needs "*".
func TestMilestones_TeamRead(t *testing.T) {
	p := setupPlan(t, "", harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, p.c, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	var plan struct {
		TemplateID string `json:"template_id"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst, nil, &plan)
	project := func(name string) string {
		return create("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
	}
	instance := func(name, project, team string) string {
		return create("/v1/instances", map[string]any{"template_id": plan.TemplateID, "team_id": team, "name": name, "project_id": project})
	}
	// Team tm_plan owns alpha and alpha-two, team tm_u owns beta. An instance of
	// gamma only claims to be of tm_u.
	alphaTwo, beta, gamma := project("alpha-two"), project("beta"), project("gamma")
	instTwo := instance("two", alphaTwo, "tm_plan")
	instance("beta", beta, "tm_u")
	instance("gamma", gamma, "tm_u")

	limited := map[string]any{"project": "alpha", "instances": []string{p.inst}, "principals": []string{"tester"}, "capabilities": []string{"work_item:read"}}
	rule := func(principal, project string, caps ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("lead", "alpha", "work_item:read", "work_item:write"),
		rule("claimer", "gamma", "work_item:read", "work_item:write"),
		rule("other", "alpha", "project:read"),
		rule("planner", "*", "work_item:read"),
		limited,
	}}, nil)
	// Hive gives its projects IDs of its own, so alpha counts by its name. The ID
	// wins where it is Flow's, so tm_u has beta but not gamma. A project with
	// neither counts for nobody.
	setTeams := func() {
		p.env.Hive.SetTeams(
			harness.HiveTeam{ID: "tm_plan", Slug: "plan", Projects: []harness.HiveProject{{ID: "prj_0f939c19530cdd8d", Name: "alpha"}, {ID: alphaTwo, Name: "alpha-two"}},
				Members: []harness.HivePrincipal{{Kind: "user", Principal: "id-member", Username: "someone"}, {Kind: "agent", Principal: "agt_1", Username: "plan-dev"}}},
			harness.HiveTeam{ID: "tm_u", Slug: "u", Projects: []harness.HiveProject{{ID: beta, Name: "gamma"}, {}}},
		)
	}
	setTeams()

	mT := p.milestone(t, map[string]any{"key": "t", "name": "T", "scope_type": "team", "scope_id": "tm_plan", "status": "active"})
	mU := p.milestone(t, map[string]any{"key": "u", "name": "U", "scope_type": "team", "scope_id": "tm_u"})
	mO := p.milestone(t, map[string]any{"key": "o", "name": "O", "scope_type": "org"})
	expect(t, p.c, http.StatusCreated, "POST", "/v1/milestones/"+mO.ID+"/links", map[string]any{"child_milestone_id": mT.ID}, nil)
	expect(t, p.c, http.StatusCreated, "POST", "/v1/milestones/"+mO.ID+"/links", map[string]any{"child_milestone_id": mU.ID}, nil)
	one := p.item(t, map[string]any{"title": "one", "milestone_id": mT.ID}).ID
	two := create("/v1/instances/"+instTwo+"/items", map[string]any{"title": "two", "milestone_id": mT.ID})

	token := func(name string) string { return p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	as := func(name string) *harness.Client { return harness.NewClient(p.env.Daemon.BaseURL(), token(name)) }
	sorted := func(list []e2eMilestone) []string {
		got := keysOf(list)
		slices.Sort(got)
		return got
	}

	for _, c := range []struct {
		who       string
		all       []string // keys in the unfiltered list
		items     []string // of T, when readable
		readT     bool
		linkedToO []string // children of the org milestone, when readable
	}{
		{"lead", []string{"o", "t"}, []string{one}, true, []string{"t"}},
		{"member", []string{"t"}, nil, true, nil},   // by principal
		{"plan-dev", []string{"t"}, nil, true, nil}, // by username
		{"planner", []string{"o", "t", "u"}, []string{one, two}, true, []string{"t", "u"}},
		{"claimer", []string{"o"}, nil, false, []string{}},
		{"other", []string{}, nil, false, nil},
		// The rule for some instances shows T for its item, nothing else.
		{"tester", []string{"t"}, []string{one}, true, nil},
	} {
		t.Run(c.who, func(t *testing.T) {
			cl := as(c.who)
			var list []e2eMilestone
			expect(t, cl, http.StatusOK, "GET", "/v1/milestones", nil, &list)
			if got := sorted(list); !slices.Equal(got, c.all) {
				t.Errorf("list = %v, want %v", got, c.all)
			}
			status := func(ok bool) int {
				if ok {
					return http.StatusOK
				}
				return http.StatusForbidden
			}
			readU, readO := slices.Contains(c.all, "u"), slices.Contains(c.all, "o")
			for path, ok := range map[string]bool{
				"/" + mT.ID: c.readT, "/" + mT.ID + "/links": c.readT, "/" + mT.ID + "/items": c.readT, "?scope_type=team&scope_id=tm_plan": c.readT,
				"/" + mU.ID: readU, "/" + mU.ID + "/links": readU, "/" + mU.ID + "/items": readU, "?scope_type=team&scope_id=tm_u": readU,
				"/" + mO.ID: readO, "/" + mO.ID + "/links": readO, "/" + mO.ID + "/items": readO, "?scope_type=org": readO,
			} {
				expect(t, cl, status(ok), "GET", "/v1/milestones"+path, nil, nil)
			}
			if c.readT {
				var items []e2ePlanItem
				expect(t, cl, http.StatusOK, "GET", "/v1/milestones/"+mT.ID+"/items", nil, &items)
				if got := itemIDs(items); !slices.Equal(got, sortedIDs(c.items...)) {
					t.Errorf("items of T = %v, want %v", got, c.items)
				}
			}
			if readO {
				var links e2eMilestoneLinks
				expect(t, cl, http.StatusOK, "GET", "/v1/milestones/"+mO.ID+"/links", nil, &links)
				if got := sorted(links.Children); !slices.Equal(got, c.linkedToO) {
					t.Errorf("children of O = %v, want %v", got, c.linkedToO)
				}
			}

			// MCP gives the same answers.
			mc := harness.NewMCPClient(p.env.Daemon.BaseURL()+"/mcp", token(c.who))
			if err := mc.Initialize(); err != nil {
				t.Fatal(err)
			}
			res, err := mc.Call("list_milestones", map[string]any{})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(res)
			for key, id := range map[string]string{"t": mT.ID, "u": mU.ID, "o": mO.ID} {
				if strings.Contains(string(raw), id) != slices.Contains(c.all, key) {
					t.Errorf("MCP list_milestones = %s, want %v", raw, c.all)
				}
				_, err := mc.Call("list_milestone_links", map[string]any{"milestone_id": id})
				if (err == nil) != slices.Contains(c.all, key) {
					t.Errorf("MCP links of %s: %v", key, err)
				}
			}
		})
	}

	// Reading gives no write.
	for _, who := range []string{"lead", "member", "planner"} {
		for _, id := range []string{mT.ID, mO.ID} {
			expect(t, as(who), http.StatusForbidden, "PATCH", "/v1/milestones/"+id, map[string]any{"name": "x"}, nil)
			expect(t, as(who), http.StatusForbidden, "POST", "/v1/milestones/"+id+"/complete", map[string]any{}, nil)
		}
		expect(t, as(who), http.StatusForbidden, "POST", "/v1/milestones", map[string]any{"key": "n", "name": "N", "scope_type": "team", "scope_id": "tm_plan"}, nil)
	}

	// Without an answer from Hive only "*" readers see team milestones.
	p.env.Hive.SetTeams()
	expect(t, as("lead"), http.StatusForbidden, "GET", "/v1/milestones/"+mT.ID, nil, nil)
	expect(t, as("lead"), http.StatusOK, "GET", "/v1/milestones", nil, nil)
	expect(t, as("planner"), http.StatusOK, "GET", "/v1/milestones/"+mT.ID, nil, nil)
	setTeams()
	expect(t, as("lead"), http.StatusOK, "GET", "/v1/milestones/"+mT.ID, nil, nil)
}
