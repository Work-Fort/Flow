// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// newSubjectEnv adds, to newActionEnv, a gate for role reviewers with an
// approval subject and items waiting there: two apps in alpha, app a1 in beta
// (ann may only read it) and app a1 in gamma (ann may not read it).
func newSubjectEnv(t *testing.T) *actionEnv {
	t.Helper()
	e := newActionEnv(t, nil)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(e.store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_sub", Key: "sub", Name: "release", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_sub_work", TemplateID: "tpl_sub", Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_sub_gate", TemplateID: "tpl_sub", Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1, ApproverRoleID: "reviewers", RejectionStepID: "stp_sub_work",
					Subject: &domain.GateSubjectConfig{Kind: "release", Params: map[string]string{"app_id": "x"}}}},
			{ID: "stp_sub_done", TemplateID: "tpl_sub", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_sub_submit", TemplateID: "tpl_sub", Key: "submit", FromStepID: "stp_sub_work", ToStepID: "stp_sub_gate"},
			{ID: "trn_sub_pass", TemplateID: "tpl_sub", Key: "pass", FromStepID: "stp_sub_gate", ToStepID: "stp_sub_done"},
			{ID: "trn_sub_back", TemplateID: "tpl_sub", Key: "back", FromStepID: "stp_sub_gate", ToStepID: "stp_sub_work"},
		},
	}))
	must(e.store.CreateProject(ctx, &domain.Project{ID: "prj_gamma", Name: "gamma", ChannelName: "#gamma", VocabularyID: "voc_test"}))
	for _, p := range []string{"alpha", "beta", "gamma"} {
		must(e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_sub_" + p, TemplateID: "tpl_sub", TemplateVersion: 1, TeamID: "tm_1",
			ProjectID: "prj_" + p, Name: p + "-release", Status: domain.InstanceStatusActive}))
	}
	gate := "stp_sub_gate"
	for _, w := range []struct{ id, project, app string }{
		{"wi_s_a1", "alpha", "a1"}, {"wi_s_a1b", "alpha", "a1"}, {"wi_s_a2", "alpha", "a2"}, {"wi_s_beta", "beta", "a1"}, {"wi_s_gamma", "gamma", "a1"},
	} {
		must(e.store.CreateWorkItem(ctx, &domain.WorkItem{ID: w.id, InstanceID: "ins_sub_" + w.project, Title: w.id, CurrentStepID: "stp_sub_work", Priority: domain.PriorityNormal}))
		g := &domain.GateSubject{ID: "gsub_" + w.id, WorkItemID: w.id, StepID: gate, Kind: "release", Ref: strings.Repeat("a", 40),
			Details: []domain.GateSubjectDetail{{Key: "app", Label: "App", Value: "App " + w.app}},
			Action:  map[string]string{"project_id": "p1", "app_id": w.app, "target": "https://x:1/" + w.app + ",live"}}
		g.Digest = g.ComputeDigest()
		_, err := e.store.PatchWorkItem(ctx, w.id, &domain.WorkItemPatch{CurrentStepID: &gate, GateSubject: g})
		must(err)
	}
	return e
}

func TestSearchWorkItems_BySubject(t *testing.T) {
	e := newSubjectEnv(t)
	root := flowauth.Identity{Subject: "root", Username: "root", AuthMethod: "oidc"}
	stranger := flowauth.Identity{Subject: "eve", Username: "eve", AuthMethod: "oidc"}
	const app = "subject_kind=release&subject_action=project_id:p1&subject_action=app_id:a1"
	for _, tc := range []struct {
		id    flowauth.Identity
		query string
		want  string
	}{
		{root, app, "wi_s_a1 wi_s_a1b wi_s_beta wi_s_gamma"},
		{annIdentity, app, "wi_s_a1 wi_s_a1b wi_s_beta"},
		{annIdentity, app + "&needs_my_action=true", "wi_s_a1 wi_s_a1b"},
		{annIdentity, app + "&instance_id=ins_sub_gamma", ""},
		{annIdentity, app + "&step_type=task", ""},
		{annIdentity, app + "&state=closed", ""},
		{annIdentity, app + "&q=a1b", "wi_s_a1b"},
		{annIdentity, app + "&has_pr=true", ""},
		{stranger, app, ""},
		{annIdentity, "subject_kind=release", "wi_s_a1 wi_s_a1b wi_s_a2 wi_s_beta"},
		{annIdentity, "subject_kind=other", ""},
		{annIdentity, "subject_kind=%00", ""},
		{annIdentity, "subject_kind=%ff", ""},
		{annIdentity, "subject_action=app_id:a2", "wi_s_a2"},
		{annIdentity, "subject_action=app_id:a1&subject_action=app_id:a2", ""},
		{annIdentity, "subject_action=target:https://x:1/a2,live", "wi_s_a2"},
		{annIdentity, "subject_action=app:App%20a2", ""}, // a detail, not an input
		{annIdentity, "subject_action=app_id:", ""},
		{annIdentity, "subject_action=app_id:%00", ""},
		{annIdentity, "subject_action=app_id:%ff", ""},
	} {
		items, total := e.search(tc.id, tc.query+"&limit=50")
		got := entryIDs(items)
		slices.Sort(got)
		if strings.Join(got, " ") != tc.want || total != len(got) {
			t.Errorf("%s %s = %v (total %d), want %s", tc.id.Username, tc.query, got, total, tc.want)
		}
	}
	for _, q := range []string{app, app + "&needs_my_action=true"} {
		if items, total := e.search(annIdentity, q+"&limit=1&offset=1"); len(items) != 1 || total < 2 {
			t.Errorf("page of %s: %d items, total %d", q, len(items), total)
		}
	}

	// An item that left the gate no longer matches.
	done := "stp_sub_done"
	if _, err := e.store.PatchWorkItem(context.Background(), "wi_s_a2", &domain.WorkItemPatch{CurrentStepID: &done}); err != nil {
		t.Fatal(err)
	}
	if items, _ := e.search(annIdentity, "subject_action=app_id:a2"); len(items) != 0 {
		t.Errorf("after the gate: %v", entryIDs(items))
	}
}

func TestSearchWorkItems_SubjectActionLimits(t *testing.T) {
	e := newSubjectEnv(t)
	entry := func(k, v int) string {
		return "subject_action=" + strings.Repeat("k", k) + ":" + strings.Repeat("v", v)
	}
	for query, want := range map[string]int{
		"subject_action=app_id":                     http.StatusBadRequest,
		"subject_action=":                           http.StatusBadRequest,
		"subject_action=:a1":                        http.StatusBadRequest,
		entry(63, 256):                              http.StatusOK,
		entry(64, 1):                                http.StatusBadRequest,
		entry(1, 257):                               http.StatusBadRequest,
		strings.Repeat("subject_action=a:b&", 8):    http.StatusOK,
		strings.Repeat("subject_action=a:b&", 9):    http.StatusBadRequest,
		"subject_action=app_id:a1&sort=nonsense":    http.StatusUnprocessableEntity,
		"include=subject&include=later&include=a,b": http.StatusOK,
	} {
		if status, raw := e.do(&annIdentity, http.MethodGet, "/v1/items?"+query, ""); status != want {
			t.Errorf("%.60s: %d %s, want %d", query, status, raw, want)
		}
	}
}

func TestSearchWorkItems_IncludeSubject(t *testing.T) {
	e := newSubjectEnv(t)
	rows := func(raw []byte) map[string]*flowv1.WorkItemRow {
		t.Helper()
		var res flowv1.SearchWorkItemsResponse
		if err := wire.Unmarshal(raw, &res); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		out := map[string]*flowv1.WorkItemRow{}
		for _, row := range res.GetItems() {
			out[row.GetId()] = row
		}
		return out
	}
	for _, q := range []string{"limit=100", "limit=100&needs_my_action=true"} {
		_, raw := e.do(&annIdentity, http.MethodGet, "/v1/items?include=later&include=subject&"+q, "")
		all := rows(raw)
		if all["wi_s_a1"] == nil || all["wi_ha_mine"] == nil || all["wi_rev"] == nil {
			t.Fatalf("%s: %s", q, raw)
		}
		for id, row := range all {
			_, raw := e.do(&annIdentity, http.MethodGet, "/v1/items/"+id+"/gate", "")
			var gate flowv1.ItemGate
			if err := wire.Unmarshal(raw, &gate); err != nil {
				t.Fatalf("%s: %v", raw, err)
			}
			if !proto.Equal(row.GetSubject(), gate.GetSubject()) || (row.GetSubject() != nil) != strings.HasPrefix(id, "wi_s_") {
				t.Errorf("%s: subject %v, gate %v", id, row.GetSubject(), gate.GetSubject())
			}
		}
	}
	if _, raw := e.do(&annIdentity, http.MethodGet, "/v1/items?subject_kind=release", ""); strings.Contains(string(raw), `"subject"`) {
		t.Errorf("subject sent without include: %s", raw)
	}

	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: e.store, Svc: e.svc, Authz: e.authz})
	call := func(args map[string]any) *mcp.CallToolResult {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Name, req.Params.Arguments = "search_work_items", args
		res, err := tools.GetTool("search_work_items").Handler(flowauth.ContextWithIdentity(context.Background(), annIdentity), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := call(map[string]any{"subject_kind": "release", "subject_action": []any{"project_id:p1", "app_id:a2"}, "include": []any{"subject"}})
	q := url.Values{"subject_kind": {"release"}, "subject_action": {"project_id:p1", "app_id:a2"}, "include": {"subject"}}
	_, rest := e.do(&annIdentity, http.MethodGet, "/v1/items?"+q.Encode(), "")
	if text := res.Content[0].(mcp.TextContent).Text; res.IsError || text != string(rest) || len(rows(rest)) != 1 {
		t.Errorf("MCP: %s, want the REST answer %s", text, rest)
	}
	if res := call(map[string]any{"subject_action": []any{"app_id"}}); !res.IsError {
		t.Errorf("MCP accepts a subject_action without a value: %v", res)
	}
}
