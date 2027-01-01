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

// A card counts only answers from people who may approve in Flow. Its "for"
// narrows that further and grants nothing.
func TestTesterGuards_GateCardGrant(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=boss"))
	defer env.Cleanup(t)
	client := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-"+name, name, name, "user"))
	}
	boss, sf := client("boss"), client("sharkfin")
	var prj struct {
		ID string `json:"id"`
	}
	expect(t, boss, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "show", "channel_name": "#show"}, &prj)
	var unbound struct {
		TemplateID string `json:"template_id"`
	}
	expect(t, boss, http.StatusOK, "GET", "/v1/instances/"+seedReviewGate(t, boss, "show", nil), nil, &unbound)
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, boss, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": unbound.TemplateID, "team_id": "team-show", "name": "show-bound", "project_id": prj.ID,
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{"notify_channel": "show"}}},
	}, &inst)
	instID := inst.ID
	expect(t, boss, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "*", "principals": []string{"sharkfin"}, "capabilities": []string{"webhook:receive:sharkfin"}},
		map[string]any{"project": "show", "principals": []string{"kaz"}, "capabilities": []string{"work_item:write"}},
		map[string]any{"project": "show", "principals": []string{"viewer"}, "capabilities": []string{"work_item:read"}},
	}}, nil)

	wi := submitToReview(t, boss, instID, nil)
	var card gateCardVM
	expect(t, boss, http.StatusCreated, "POST", "/v1/items/"+wi+"/gate-card", map[string]any{}, &card)
	answer(t, sf, card.QuestionMessageID, 901, "t-kaz", []string{"A"}, "")
	answer(t, sf, card.QuestionMessageID, 902, "viewer", nil, "Not yet")
	if step := itemStep(t, boss, wi); step != "stp_review" || len(itemApprovals(t, boss, wi)) != 0 {
		t.Fatalf("answers without a grant acted: step %s", step)
	}
	var audit struct {
		Events []struct {
			Type    string          `json:"type"`
			AgentID string          `json:"agent_id"`
			Payload json.RawMessage `json:"payload"`
		} `json:"events"`
	}
	expect(t, boss, http.StatusOK, "GET", "/v1/audit/_diag/by-workflow/"+instID, nil, &audit)
	var denied []string
	for _, e := range audit.Events {
		if e.Type == "gate_card_denied" {
			denied = append(denied, e.AgentID)
		}
	}
	if strings.Join(denied, ",") != "t-kaz,viewer" {
		t.Fatalf("denied = %v", denied)
	}
	answer(t, sf, card.QuestionMessageID, 903, "@kaz", []string{"A"}, "")
	if step := itemStep(t, boss, wi); step != "stp_published" {
		t.Fatalf("item at %s, want stp_published", step)
	}

	named := submitToReview(t, boss, instID, nil)
	expect(t, boss, http.StatusCreated, "POST", "/v1/items/"+named+"/gate-card", map[string]any{"for": []string{"t-guest", "kaz"}}, &card)
	answer(t, sf, card.QuestionMessageID, 904, "t-guest", []string{"A"}, "")
	if step := itemStep(t, boss, named); step != "stp_review" || len(itemApprovals(t, boss, named)) != 0 {
		t.Fatalf("a named responder without a grant acted: step %s", step)
	}
	answer(t, sf, card.QuestionMessageID, 905, "kaz", []string{"A"}, "")
	if step := itemStep(t, boss, named); step != "stp_published" {
		t.Fatalf("named responder: item at %s, want stp_published", step)
	}
}

func TestTesterGuards_NoGrantReads(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=boss"))
	defer env.Cleanup(t)
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "user", Principal: "sub-dev", Username: "dev"})
	client := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-"+name, name, name, "user"))
	}
	boss := client("boss")
	var prj, inst struct {
		ID string `json:"id"`
	}
	expect(t, boss, http.StatusCreated, "POST", "/v1/projects", map[string]any{"name": "app", "channel_name": "#app"}, &prj)
	expect(t, boss, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "t", "name": "secret-inst", "project_id": prj.ID}, &inst)
	expect(t, boss, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{"title": "secret-item"}, nil)
	var res struct {
		Warnings []string `json:"warnings"`
	}
	expect(t, boss, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "app", "principals": []string{"dev"}, "capabilities": []string{"agent:read"}},
		map[string]any{"project": "none-such", "principals": []string{"*"}, "capabilities": []string{"project:read"}},
	}}, &res)
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], `to "*"`) {
		t.Fatalf("warnings = %q", res.Warnings)
	}

	for _, who := range []string{"boss", "dev"} {
		var out struct {
			Principals []json.RawMessage `json:"principals"`
		}
		if expect(t, client(who), http.StatusOK, "GET", "/v1/principals", nil, &out); len(out.Principals) != 1 {
			t.Fatalf("%s sees %d principals", who, len(out.Principals))
		}
	}
	tester := client("t-dev")
	expect(t, tester, http.StatusForbidden, "GET", "/v1/principals", nil, nil)
	// Lists that need only a sign-in are filtered: nothing of the project shows.
	for _, path := range []string{"/v1/projects", "/v1/instances", "/v1/boards", "/v1/items", "/v1/me/action-summary", "/v1/milestones", "/v1/schedules", "/v1/workers"} {
		st, raw, err := tester.GetJSON(path, nil)
		if err != nil || (st != http.StatusOK && st != http.StatusForbidden) {
			t.Fatalf("GET %s = %d %s %v", path, st, raw, err)
		}
		for _, leak := range []string{prj.ID, inst.ID, "secret-"} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("GET %s shows %s: %s", path, leak, raw)
			}
		}
	}
}

func TestTesterGuards_RequirePolicy(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=boss", "FLOW_REQUIRE_POLICY=true"))
	defer env.Cleanup(t)
	client := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-"+name, name, name, "user"))
	}
	boss, dev := client("boss"), client("dev")
	policyActive := func() bool {
		t.Helper()
		var m struct {
			Metadata struct {
				PolicyRequired bool     `json:"policy_required"`
				PolicyActive   bool     `json:"policy_active"`
				Capabilities   []string `json:"capabilities"`
			} `json:"metadata"`
		}
		// The e2e binary may have no UI built (503); the manifest is served anyway.
		if _, raw, err := boss.GetJSON("/ui/health", nil); err != nil || json.Unmarshal(raw, &m) != nil || !m.Metadata.PolicyRequired ||
			!slices.Contains(m.Metadata.Capabilities, "report") {
			t.Fatalf("/ui/health: %s %v", raw, err)
		}
		return m.Metadata.PolicyActive
	}
	if policyActive() {
		t.Fatal("a policy is active before the import")
	}
	for _, path := range []string{"/v1/templates", "/v1/projects", "/v1/schedules", "/v1/principals"} {
		expect(t, dev, http.StatusForbidden, "GET", path, nil, nil)
		expect(t, boss, http.StatusOK, "GET", path, nil, nil)
	}
	expect(t, boss, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"template:read"}},
	}}, nil)
	if !policyActive() {
		t.Fatal("no policy active after the import")
	}
	expect(t, dev, http.StatusOK, "GET", "/v1/templates", nil, nil)
	expect(t, dev, http.StatusForbidden, "GET", "/v1/principals", nil, nil)
}

// Without a policy and without --require-policy nothing is checked, as before.
func TestTesterGuards_DefaultUnchanged(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("sub-any", "any", "Any", "user"))
	expect(t, c, http.StatusOK, "GET", "/v1/principals", nil, nil)
	expect(t, c, http.StatusOK, "GET", "/v1/templates", nil, nil)
	if _, raw, err := c.GetJSON("/ui/health", nil); err != nil || strings.Contains(string(raw), "policy_") {
		t.Fatalf("/ui/health: %s %v", raw, err)
	}
}
