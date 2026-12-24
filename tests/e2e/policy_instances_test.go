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

// TestPolicyInstances checks a rule for one instance: its principal must not
// learn anything about another instance of the same project, and may create and
// comment on items without moving or changing them.
func TestPolicyInstances(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	token := func(name string) string { return env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil) }
	kaz, tess := harness.NewClient(base, token("kazw")), harness.NewClient(base, token("tess"))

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
	insA, insB := instance("feedback"), instance("internal")
	milestone := func(key string) string {
		return create(kaz, "/v1/milestones", map[string]any{"key": key, "name": key, "scope_type": "project", "scope_id": project})
	}
	shared, secret := milestone("shared"), milestone("secret-plan")
	item := func(inst, title, ms string) string {
		return create(kaz, "/v1/instances/"+inst+"/items", map[string]any{"title": title, "milestone_id": ms, "assigned_agent_id": "tess"})
	}
	itemA, itemB, itemB2 := item(insA, "visible zebra", shared), item(insB, "hidden zebra", shared), item(insB, "hidden zebra two", secret)
	comment := create(kaz, "/v1/items/"+itemB+"/comments", map[string]any{"body": "private", "notify_sharkfin": false})

	rule := func(id, principal string, instances []string, caps ...string) map[string]any {
		r := map[string]any{"id": id, "project": "software", "principals": []string{principal}, "capabilities": caps}
		if instances != nil {
			r["instances"] = instances
		}
		return r
	}
	var imported struct {
		Warnings []string `json:"warnings"`
	}
	read := []string{"instance:read", "work_item:read"}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		rule("tess", "tess", []string{"feedback"}, append(read, "work_item:write")...),
		rule("byid", "byid", []string{insA, "gone"}, append(read, "work_item:write", "work_item:transition")...),
		rule("dev", "dev", nil, append(read, "work_item:write")...),
	}}, &imported)
	if len(imported.Warnings) != 1 || !strings.Contains(imported.Warnings[0], `"gone"`) {
		t.Errorf("import warnings = %q, want one for the unknown instance", imported.Warnings)
	}
	expect(t, kaz, http.StatusBadRequest, "POST", "/v1/policy/import", map[string]any{"flow": []any{rule("x", "x", []string{insA}, "*")}}, nil)

	// Everything on the other instance is refused.
	hidden := "/v1/items/" + itemB
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/v1/instances/" + insB, nil},
		{"GET", "/v1/instances/internal", nil},
		{"GET", "/v1/instances/" + insB + "/items", nil},
		{"GET", "/v1/instances/" + insB + "/rule-runs", nil},
		{"POST", "/v1/instances/" + insB + "/rule-runs/run_x/retry", nil},
		{"POST", "/v1/instances/" + insB + "/items", map[string]any{"title": "x"}},
		{"GET", hidden, nil},
		{"GET", hidden + "/history", nil},
		{"GET", hidden + "/links", nil},
		{"GET", hidden + "/comments", nil},
		{"POST", hidden + "/comments", map[string]any{"body": "x"}},
		{"PATCH", hidden + "/comments/" + comment, map[string]any{"body": "x"}},
		{"DELETE", hidden + "/comments/" + comment, nil},
		{"GET", hidden + "/attachments", nil},
		{"POST", hidden + "/attachments", map[string]any{"sharkfin_attachment_id": "att_1"}},
		{"GET", hidden + "/approvals", nil},
		{"GET", hidden + "/gate", nil},
		{"GET", hidden + "/gate-cards", nil},
		{"GET", hidden + "/worker", nil},
		{"GET", hidden + "/worker/logs", nil},
		{"GET", "/v1/workers?instance_id=" + insB, nil},
		{"GET", "/v1/milestones/" + secret, nil},
		{"GET", "/v1/milestones/" + secret + "/items", nil},
		{"GET", "/v1/milestones/" + secret + "/links", nil},
		{"GET", "/v1/milestones?scope_type=org", nil},
		{"GET", "/v1/projects/prj_00000000/work-items", nil},
		// A new item may neither depend on it nor reveal a milestone.
		{"POST", "/v1/instances/" + insA + "/items", map[string]any{"title": "x", "depends_on": []string{itemB}}},
		{"POST", "/v1/instances/" + insA + "/items", map[string]any{"title": "x", "milestone_id": secret}},
	} {
		expect(t, tess, http.StatusForbidden, c.method, c.path, c.body, nil)
	}

	// Lists show the one instance.
	for _, path := range []string{
		"/v1/instances", "/v1/boards", "/v1/items?q=zebra", "/v1/items?needs_my_action=true",
		"/v1/projects/" + project + "/instances", "/v1/projects/" + project + "/work-items",
		"/v1/milestones", "/v1/milestones?scope_type=project&scope_id=" + project, "/v1/milestones/" + shared + "/items",
		"/v1/instances/feedback/items", "/v1/items/" + itemA,
	} {
		st, raw, err := tess.GetJSON(path, nil)
		if err != nil || st != http.StatusOK {
			t.Fatalf("GET %s = %d %s %v", path, st, raw, err)
		}
		for _, leak := range []string{insB, itemB, itemB2, secret, "internal", "hidden", "secret-plan"} {
			if strings.Contains(string(raw), leak) {
				t.Errorf("GET %s shows %q: %s", path, leak, raw)
			}
		}
		if !strings.Contains(string(raw), insA) && !strings.Contains(string(raw), shared) {
			t.Errorf("GET %s misses the readable instance: %s", path, raw)
		}
	}
	var found struct {
		Total int `json:"total"`
	}
	expect(t, tess, http.StatusOK, "GET", "/v1/items?q=zebra&instance_id="+insB, nil, &found)
	if found.Total != 0 {
		t.Errorf("search in the other instance found %d", found.Total)
	}
	var sum struct {
		Total int `json:"total_count"`
	}
	expect(t, tess, http.StatusOK, "GET", "/v1/me/action-summary", nil, &sum)
	if sum.Total != 1 {
		t.Errorf("action summary = %d, want 1", sum.Total)
	}
	var refs struct {
		Refs map[string]json.RawMessage `json:"refs"`
	}
	expect(t, tess, http.StatusOK, "POST", "/v1/refs", map[string]any{"ids": []string{itemA, itemB, insA, insB}}, &refs)
	if len(refs.Refs) != 2 || refs.Refs[itemA] == nil || refs.Refs[insA] == nil {
		t.Errorf("refs = %v", refs.Refs)
	}

	// Creating and commenting work; moving and changing do not.
	own := create(tess, "/v1/instances/feedback/items", map[string]any{"title": "from tess", "milestone_id": shared})
	create(tess, "/v1/items/"+itemA+"/comments", map[string]any{"body": "me too", "notify_sharkfin": false})
	type access struct {
		CanWrite   bool `json:"can_write"`
		CanComment bool `json:"can_comment"`
	}
	may := func(c *harness.Client, id string) (got access) {
		t.Helper()
		expect(t, c, http.StatusOK, "GET", "/v1/items/"+id, nil, &got)
		return got
	}
	if got := may(tess, own); got != (access{false, true}) {
		t.Errorf("tess on her own item: %+v", got)
	}
	start := map[string]any{"transition_id": "trn_df_start"}
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/transition", start},
		{"POST", "/approve", map[string]any{}},
		{"POST", "/reject", map[string]any{"comment": "no"}},
		{"PATCH", "", map[string]any{"title": "x"}},
		{"PATCH", "", map[string]any{"assigned_agent_id": "tess"}},
		{"POST", "/links", map[string]any{"service_type": "pr", "adapter": "github", "external_id": "1"}},
		{"POST", "/sync", nil},
		{"POST", "/close-pr", map[string]any{"comment": "x"}},
		{"POST", "/gate-card", map[string]any{"channel": "software"}},
	} {
		expect(t, tess, http.StatusForbidden, c.method, "/v1/items/"+own+c.path, c.body, nil)
	}
	expect(t, tess, http.StatusForbidden, "POST", "/v1/instances/"+insA+"/adopt-pr", map[string]any{"pr_number": 1}, nil)
	expect(t, tess, http.StatusForbidden, "PATCH", "/v1/milestones/"+shared, map[string]any{"name": "x"}, nil)

	// work_item:transition by name, and a rule without instances, move items.
	byid, dev := harness.NewClient(base, token("byid")), harness.NewClient(base, token("dev"))
	expect(t, byid, http.StatusForbidden, "GET", "/v1/items/"+itemB, nil, nil)
	if got := may(byid, own); got != (access{true, true}) {
		t.Errorf("byid: %+v", got)
	}
	expect(t, byid, http.StatusOK, "PATCH", "/v1/items/"+own, map[string]any{"title": "renamed"}, nil)
	expect(t, byid, http.StatusOK, "POST", "/v1/items/"+own+"/transition", start, nil)
	expect(t, dev, http.StatusOK, "POST", "/v1/items/"+itemB2+"/transition", start, nil)
	if got := may(dev, itemB); got != (access{true, true}) {
		t.Errorf("dev: %+v", got)
	}

	// MCP gives the same answers.
	mc := harness.NewMCPClient(base+"/mcp", token("tess"))
	if err := mc.Initialize(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"get_work_item", map[string]any{"id": itemB}},
		{"list_work_items", map[string]any{"instance_id": insB}},
		{"get_instance_status", map[string]any{"id": insB}},
		{"create_work_item", map[string]any{"instance_id": insB, "title": "x"}},
		{"list_milestone_items", map[string]any{"milestone_id": secret}},
		{"transition_work_item", map[string]any{"id": own, "transition_id": "trn_df_start"}},
		{"approve_work_item", map[string]any{"id": own}},
		{"reject_work_item", map[string]any{"id": own}},
		{"assign_work_item", map[string]any{"id": own, "agent_id": "tess"}},
		{"update_work_item", map[string]any{"id": own, "title": "x"}},
	} {
		if _, err := mc.Call(c.tool, c.args); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Errorf("MCP %s %v: %v, want permission denied", c.tool, c.args, err)
		}
	}
	for tool, args := range map[string]map[string]any{
		"list_instances": {}, "search_work_items": {"q": "zebra"}, "list_my_work_items": {}, "list_milestones": {},
		"list_milestone_items": {"milestone_id": shared},
	} {
		res, err := mc.Call(tool, args)
		if err != nil {
			t.Errorf("MCP %s: %v", tool, err)
			continue
		}
		raw, _ := json.Marshal(res)
		if s := string(raw); strings.Contains(s, insB) || strings.Contains(s, "hidden") || strings.Contains(s, secret) ||
			!strings.Contains(s, insA) && !strings.Contains(s, shared) {
			t.Errorf("MCP %s = %s", tool, s)
		}
	}

	// The dry run agrees, and says which instance it means.
	for _, c := range []struct {
		capability, instance string
		want                 bool
	}{
		{"work_item:read", insA, true}, {"work_item:read", "feedback", true}, {"work_item:read", insB, false},
		{"work_item:read", "", false}, {"work_item:write", insA, true}, {"work_item:transition", insA, false},
	} {
		var out struct {
			Allowed bool `json:"allowed"`
		}
		expect(t, kaz, http.StatusOK, "POST", "/v1/policy/check", map[string]any{
			"username": "tess", "capability": c.capability, "target_project": project, "target_instance": c.instance,
		}, &out)
		if out.Allowed != c.want {
			t.Errorf("eval %s on %q = %v", c.capability, c.instance, out.Allowed)
		}
	}

	// Rules keep their instances through an edit of something else, and [] lifts
	// the limit.
	instancesOf := func() []string {
		t.Helper()
		var rules []struct {
			ID        string   `json:"id"`
			Instances []string `json:"instances"`
		}
		expect(t, kaz, http.StatusOK, "GET", "/v1/policy/rules", nil, &rules)
		for _, r := range rules {
			if r.ID == "tess" {
				return r.Instances
			}
		}
		t.Fatal("rule tess is gone")
		return nil
	}
	expect(t, kaz, http.StatusOK, "PATCH", "/v1/policy/rules/tess", map[string]any{"description": "testers"}, nil)
	if got := instancesOf(); !slices.Equal(got, []string{insA}) {
		t.Errorf("instances after an edit = %q, want the ID", got)
	}

	// The key was saved as the ID, in both views of the policy, so the grant
	// stays with the instance when its key changes and another one takes it.
	var doc struct {
		Flow []struct {
			ID        string   `json:"id"`
			Instances []string `json:"instances"`
		} `json:"flow"`
	}
	expect(t, kaz, http.StatusOK, "GET", "/v1/policy", nil, &doc)
	if len(doc.Flow) != 3 || !slices.Equal(doc.Flow[0].Instances, []string{insA}) || !slices.Equal(doc.Flow[1].Instances, []string{insA, "gone"}) {
		t.Errorf("policy = %+v", doc.Flow)
	}
	var view sharedPolicyView
	expect(t, kaz, http.StatusOK, "GET", "/v1/policy/shared", nil, &view)
	for _, g := range view.Snapshot.Policy.Rules[0].Grants {
		if g.Scope["instance"] != insA {
			t.Errorf("shared grant = %+v, want instance %s", g, insA)
		}
	}
	expect(t, kaz, http.StatusOK, "PATCH", "/v1/instances/"+insA, map[string]any{"key": "feedback-old"}, nil)
	expect(t, kaz, http.StatusOK, "PATCH", "/v1/instances/"+insB, map[string]any{"key": "feedback"}, nil)
	expect(t, tess, http.StatusOK, "GET", "/v1/items/"+itemA, nil, nil)
	expect(t, tess, http.StatusForbidden, "GET", "/v1/items/"+itemB, nil, nil)

	// A key that is still in the saved policy is an ID in the shared view as
	// soon as an instance has it.
	late := instance("gone")
	view = sharedPolicyView{}
	expect(t, kaz, http.StatusOK, "GET", "/v1/policy/shared", nil, &view)
	var scopes []string
	for _, g := range view.Snapshot.Policy.Rules[1].Grants {
		scopes = append(scopes, g.Scope["instance"])
	}
	if !slices.Contains(scopes, late) || slices.Contains(scopes, "gone") {
		t.Errorf("shared scopes = %q, want %s and no key", scopes, late)
	}

	expect(t, kaz, http.StatusOK, "PATCH", "/v1/policy/rules/tess", map[string]any{"instances": []string{}}, nil)
	if got := instancesOf(); len(got) != 0 {
		t.Errorf("instances after lifting the limit = %q", got)
	}
	expect(t, tess, http.StatusOK, "GET", "/v1/items/"+itemB, nil, nil)
}

// TestPolicyInstances_Notifications checks that the stream of a principal with
// a rule for one instance leaves out the other, live and on replay.
func TestPolicyInstances_Notifications(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_BOOTSTRAP_ADMIN=kazw"))
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	kaz := harness.NewClient(base, env.JWKS.SignJWTWithGroups("id-kazw", "kazw", "kazw", nil))
	tess := env.JWKS.SignJWTWithGroups("id-tess", "tess", "tess", nil)
	create := func(path string, body map[string]any) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		expect(t, kaz, http.StatusCreated, "POST", path, body, &out)
		return out.ID
	}
	project := create("/v1/projects", map[string]any{"name": "software", "channel_name": "#software"})
	ins := map[string]string{}
	for _, key := range []string{"feedback", "internal"} {
		ins[key] = create("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_human_action", "team_id": "t", "name": key, "key": key, "project_id": project,
		})
	}
	expect(t, kaz, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{map[string]any{
		"project": project, "instances": []string{"feedback"}, "principals": []string{"tess"}, "capabilities": []string{"work_item:read"},
	}}}, nil)
	assign := func(inst, title string) string {
		return create("/v1/instances/"+ins[inst]+"/items", map[string]any{"title": title, "assigned_agent_id": "tess"})
	}

	ws, _, err := harness.DialWS(base, "/v1/notifications/subscribe?since=0", tess, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	wantBadge(t, readFrame(t, ws), 0)
	assign("internal", "hidden")
	// The next frame is the visible item's: rows are sent in order.
	visible := assign("feedback", "visible")
	if f := readFrame(t, ws); f["channel"] != visible {
		t.Fatalf("frame = %v, want the item %s", f, visible)
	}
	wantBadge(t, readFrame(t, ws), 1)

	again, _, err := harness.DialWS(base, "/v1/notifications/subscribe?since=0", tess, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if f := readFrame(t, again); f["channel"] != visible {
		t.Fatalf("replayed frame = %v, want the item %s", f, visible)
	}
	wantBadge(t, readFrame(t, again), 1)
}
