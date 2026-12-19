// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWakeRules_DualForgePresets covers the wake presets of a dual-forge
// instance end to end: a blocked_by link made through REST is kept both
// ways, and closing the blocker (the last active item) posts both the
// unblocked notice and the idle-backlog wake, listing the now-ready item.
func TestWakeRules_DualForgePresets(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "wake", "name": "Wake",
		"integration_configs": []map[string]any{{"adapter_type": "chat", "config": map[string]any{"channel": "wake-chan"}}},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	type item struct {
		ID string `json:"id"`
	}
	newItem := func(title string) string {
		t.Helper()
		var it item
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": title}, &it); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		return it.ID
	}
	blocker, blocked := newItem("Blocker"), newItem("Blocked")
	if status, body, err := c.PostJSON("/v1/items/"+blocked+"/links", map[string]any{
		"adapter": "flow", "service_type": "blocked_by", "external_id": blocker,
	}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("link: status=%d body=%s err=%v", status, body, err)
	}
	var links []struct {
		ServiceType string `json:"service_type"`
		ExternalID  string `json:"external_id"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+blocker+"/links", &links); err != nil || status != http.StatusOK {
		t.Fatalf("links: status=%d body=%s err=%v", status, body, err)
	}
	if len(links) != 1 || links[0].ServiceType != "blocks" || links[0].ExternalID != blocked {
		t.Fatalf("blocker links = %+v, want blocks %s", links, blocked)
	}
	if status, body, err := c.PostJSON("/v1/items/"+blocked+"/links", map[string]any{
		"adapter": "flow", "service_type": "blocks", "external_id": "wi_missing",
	}, nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("link to a missing item: status=%d body=%s err=%v", status, body, err)
	}

	move := func(id, tr string) {
		t.Helper()
		if status, body, err := c.PostJSON("/v1/items/"+id+"/transition", map[string]any{"transition_id": tr, "actor_agent_id": "usr-dev", "reason": "superseded"}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("transition %s %s: status=%d body=%s err=%v", id, tr, status, body, err)
		}
	}
	move(blocker, "trn_df_triage_close")

	posts := func(substr string) []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "wake-chan" && strings.Contains(m.Body, substr) {
				out = append(out, m)
			}
		}
		return out
	}
	eventually(t, "unblocked and idle posts", func() bool {
		return len(posts("is now unblocked")) == 1 && len(posts("has no active work")) == 1
	})
	if p := posts("is now unblocked")[0]; !strings.Contains(p.Body, blocked) || !strings.Contains(p.Body, blocker) {
		t.Errorf("unblocked post = %q", p.Body)
	}
	if p := posts("has no active work")[0]; !strings.Contains(p.Body, "(1)") || !strings.Contains(p.Body, blocked) {
		t.Errorf("idle post = %q, want 1 ready item: %s", p.Body, blocked)
	}
}

// TestItemLinks_BlockingPolicy checks who may block an item of another
// project: adding and removing a blocking link needs write on the blocked
// item and read on the blocker, whichever item the request names.
func TestItemLinks_BlockingPolicy(t *testing.T) {
	p := setupPlan(t, "", harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	var inst struct {
		TemplateID string `json:"template_id"`
	}
	expect(t, p.c, http.StatusOK, "GET", "/v1/instances/"+p.inst, nil, &inst)
	var beta, betaInst, b struct {
		ID string `json:"id"`
	}
	expect(t, p.c, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "beta", "channel_name": "#beta"}, &beta)
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": inst.TemplateID, "team_id": "tm_beta", "name": "beta-plan", "project_id": beta.ID,
	}, &betaInst)
	a, a2 := p.item(t, map[string]any{"title": "alpha"}).ID, p.item(t, map[string]any{"title": "alpha 2"}).ID
	expect(t, p.c, http.StatusCreated, "POST", "/v1/instances/"+betaInst.ID+"/items", map[string]any{"title": "beta"}, &b)
	rule := func(principal, project string, caps ...string) map[string]any {
		return map[string]any{"project": project, "principals": []string{principal}, "capabilities": caps}
	}
	expect(t, p.c, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("lead", "alpha", "work_item:read", "work_item:write"),
		rule("lead", "beta", "work_item:read"),
		rule("outsider", "alpha", "work_item:read", "work_item:write"),
		rule("planner", "*", "work_item:read", "work_item:write"),
	}}, nil)
	as := func(name string) *harness.Client {
		return harness.NewClient(p.env.Daemon.BaseURL(), p.env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	lead, outsider, planner := as("lead"), as("outsider"), as("planner")
	link := func(c *harness.Client, status int, from, typ, to string) {
		t.Helper()
		expect(t, c, status, "POST", "/v1/items/"+from+"/links", map[string]any{"adapter": "flow", "service_type": typ, "external_id": to}, nil)
	}
	unlink := func(c *harness.Client, status int, from, typ, to string) {
		t.Helper()
		q := url.Values{"adapter": {"flow"}, "service_type": {typ}, "external_id": {to}}
		expect(t, c, status, "DELETE", "/v1/items/"+from+"/links?"+q.Encode(), nil, nil)
	}
	count := func(want int) {
		t.Helper()
		for _, id := range []string{a, b.ID} {
			var links []any
			expect(t, planner, http.StatusOK, "GET", "/v1/items/"+id+"/links", nil, &links)
			if len(links) != want {
				t.Fatalf("links of %s = %v, want %d", id, links, want)
			}
		}
	}

	// Read on beta doesn't let lead block its item, from either side.
	link(lead, http.StatusForbidden, a, "blocks", b.ID)
	link(lead, http.StatusForbidden, b.ID, "blocked_by", a)
	// Without read on beta, its item can't be named as a blocker either.
	link(outsider, http.StatusForbidden, a, "blocked_by", b.ID)
	link(outsider, http.StatusForbidden, b.ID, "blocks", a)
	count(0)
	// The other way round lead writes the blocked item, from either side.
	link(lead, http.StatusOK, a, "blocked_by", b.ID)
	count(1)
	unlink(outsider, http.StatusForbidden, a, "blocked_by", b.ID)
	count(1)
	unlink(lead, http.StatusNoContent, b.ID, "blocks", a)
	count(0)
	link(lead, http.StatusOK, b.ID, "blocks", a)
	count(1)
	unlink(lead, http.StatusNoContent, a, "blocked_by", b.ID)
	unlink(lead, http.StatusNotFound, a, "blocked_by", b.ID)
	count(0)
	link(planner, http.StatusOK, a, "blocks", b.ID)
	unlink(lead, http.StatusForbidden, a, "blocks", b.ID)
	unlink(lead, http.StatusForbidden, b.ID, "blocked_by", a)
	count(1)

	// b blocking a2 is fine; a2 blocking a would close a cycle.
	link(lead, http.StatusOK, a2, "blocked_by", b.ID)
	status, body, err := lead.PostJSON("/v1/items/"+a2+"/links", map[string]any{"adapter": "flow", "service_type": "blocks", "external_id": a}, nil)
	if err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("cycle: status=%d body=%s err=%v", status, body, err)
	}
	for _, id := range []string{a, a2, b.ID} {
		if !strings.Contains(string(body), id) {
			t.Errorf("cycle refusal %s doesn't name %s", body, id)
		}
	}
	link(lead, http.StatusUnprocessableEntity, a, "blocks", a)
	unlink(planner, http.StatusNoContent, a, "blocks", b.ID)
	link(lead, http.StatusOK, a2, "blocks", a)
}
