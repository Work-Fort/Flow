// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
)

// The samples of TestFlowSearchWorkItemsRoundTrip in Proto's
// wire/shared_types_test.go (Proto has no sample file for this message): a row
// with a pull request, one without it and with unset optional fields, and an
// empty result.
const (
	protoItemsSample = `{"items":[{"id":"wi_6450fabc","title":"Add types","instance_id":"ins_1","instance_name":"proto-sdlc",` +
		`"template_id":"tpl_1","current_step_id":"stp_df_in_progress","status":"In progress","tone":"info",` +
		`"step_type":"task","is_terminal":false,"assigned_agent_id":"agt_1","priority":"high",` +
		`"requester":"workfort-lead","due_at":"2026-12-24","action_urls_count":2,"url":"/flow/items/wi_6450fabc",` +
		`"created_at":"2026-12-20T10:00:00Z","updated_at":"2026-12-21T20:57:44.112368558Z",` +
		`"pr":{"forge":"github","repo":"Work-Fort/Proto","number":17,"url":"https://github.com/Work-Fort/Proto/pull/17",` +
		`"state":"open","combine_repo":"proto","combine_branch":"feat/x"}},` +
		`{"id":"wi_2","title":"Done","instance_id":"ins_1","instance_name":"proto-sdlc","current_step_id":"stp_done",` +
		`"is_terminal":true,"priority":"normal","url":"/flow/items/wi_2","updated_at":"2026-12-21T00:00:00Z"}],` +
		`"total":40}`
	protoNoItemsSample = `{"total":0}`
)

// Items holding the samples' values are sent as the samples, but for the
// values Flow derives itself.
func TestSearchWorkItems_MatchesProtoSample(t *testing.T) {
	var want flowv1.SearchWorkItemsResponse
	if err := wire.Unmarshal([]byte(protoItemsSample), &want); err != nil {
		t.Fatal(err)
	}
	// A built-in template already has the sample's step ID.
	want.GetItems()[0].CurrentStepId = "stp_wip"
	ctx := context.Background()
	store := seedRefsStore(t)
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_1", Key: "proto", Name: "proto", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_first", TemplateID: "tpl_1", Key: "first", Name: "First", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_wip", TemplateID: "tpl_1", Key: "wip", Name: "In progress", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_done", TemplateID: "tpl_1", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_a", TemplateID: "tpl_1", Key: "a", FromStepID: "stp_first", ToStepID: "stp_wip"},
			{ID: "trn_b", TemplateID: "tpl_1", Key: "b", FromStepID: "stp_wip", ToStepID: "stp_done"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_1", TemplateID: "tpl_1", TemplateVersion: 1, TeamID: "tm_1", Name: "proto-sdlc", Status: domain.InstanceStatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range want.GetItems() {
		w := &domain.WorkItem{
			ID: row.GetId(), InstanceID: row.GetInstanceId(), Title: row.GetTitle(), CurrentStepID: row.GetCurrentStepId(),
			AssignedAgentID: row.GetAssignedAgentId(), Priority: domain.Priority(row.GetPriority()),
			CreatedAt: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), UpdatedAt: row.GetUpdatedAt().AsTime(),
		}
		if pr := row.GetPr(); pr != nil {
			w.Fields, _ = json.Marshal(map[string]any{
				"requester": row.GetRequester(), "due_at": row.GetDueAt(), "action_urls": []any{"a", "b"},
				"github_repo": pr.GetRepo(), "github_pr_number": pr.GetNumber(), "github_pr_url": pr.GetUrl(),
				"github_pr_state": pr.GetState(), "combine_repo": pr.GetCombineRepo(), "combine_branch": pr.GetCombineBranch(),
			})
		}
		if err := store.CreateWorkItem(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerWorkItemSearchRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), store, nil, nil)
	e := &actionEnv{t: t, store: store, mux: mux}
	id := flowauth.Identity{Subject: "alice", Username: "alice", AuthMethod: "oidc"}
	status, raw := e.do(&id, http.MethodGet, "/v1/items?instance_id=ins_1", "")
	if status != http.StatusOK {
		t.Fatalf("status %d: %s", status, raw)
	}

	// What Flow derives: its own links, template keys, the project (none),
	// the total of this store, and the step and creation time the sample's
	// second row leaves out.
	want.Total = proto.Int32(2)
	for _, row := range want.GetItems() {
		row.Url, row.TemplateId, row.TemplateKey = workItemURL(row.GetId(), ""), "tpl_1", "proto"
	}
	done := want.GetItems()[1]
	done.Status, done.Tone, done.StepType = "Done", "success", "task"
	done.CreatedAt = want.GetItems()[0].GetCreatedAt()
	var got flowv1.SearchWorkItemsResponse
	if err := wire.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	if !proto.Equal(&got, &want) {
		t.Errorf("got  %s\nwant %v", raw, &want)
	}
	wantRaw, err := wire.Marshal(&want)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(wantRaw) {
		t.Errorf("got  %s\nwant %s", raw, wantRaw)
	}
	for _, absent := range []string{`"action_kind"`, `"project_id"`, `"project_name"`, "null", `""`} {
		if strings.Contains(string(raw), absent) {
			t.Errorf("%s is sent for an unset value: %s", absent, raw)
		}
	}
	if !strings.Contains(string(raw), `"is_terminal":false`) {
		t.Errorf("is_terminal false is not sent: %s", raw)
	}

	// A page past the last match has a total and no items.
	if _, raw := e.do(&id, http.MethodGet, "/v1/items?instance_id=ins_1&offset=2", ""); string(raw) != `{"total":2}` {
		t.Errorf("past the end: %s", raw)
	}
}

func TestSearchWorkItems_EmptyMatchesProtoSample(t *testing.T) {
	e := newActionEnv(t, nil)
	for _, q := range []string{"q=nothing-has-this", "instance_id=ins_unknown", "assignee=nobody", "has_pr=true&pr_number=999", "needs_my_action=true&instance_id=ins_alpha"} {
		if status, raw := e.do(&annIdentity, http.MethodGet, "/v1/items?"+q, ""); status != http.StatusOK || string(raw) != protoNoItemsSample {
			t.Errorf("%s: %d %s, want %s", q, status, raw, protoNoItemsSample)
		}
	}
}

func TestWorkItemPRLink_Proto(t *testing.T) {
	if got := (*workItemPRLink)(nil).proto(); got != nil {
		t.Errorf("no link = %v", got)
	}
	if got := (&workItemPRLink{Forge: "github", Number: 1 << 40}).proto(); got.GetNumber() != 0 || got.GetForge() != "github" {
		t.Errorf("number beyond int32 = %v", got)
	}
}

// The OpenAPI document describes the route with exactly the Proto fields Flow sends.
func TestSearchWorkItems_OpenAPI(t *testing.T) {
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("test", "1"))
	registerWorkItemSearchRoutes(api, seedRefsStore(t), nil, nil)
	op := api.OpenAPI().Paths["/v1/items"].Get
	if op == nil || len(op.Parameters) != reflect.TypeFor[SearchWorkItemsInput]().NumField() {
		t.Fatalf("GET /v1/items = %+v", op)
	}
	resp := op.Responses["200"]
	if resp == nil || resp.Content["application/json"] == nil || len(resp.Content) != 1 {
		t.Fatalf("200 = %+v", resp)
	}
	reg := api.OpenAPI().Components.Schemas
	deref := func(s *huma.Schema) *huma.Schema {
		if s.Ref != "" {
			return reg.SchemaFromRef(s.Ref)
		}
		return s
	}
	// Proto fields Flow does not send yet, so it doesn't document them.
	notSent := map[protoreflect.Name][]protoreflect.Name{"WorkItemRow": {"tags"}}
	var check func(s *huma.Schema, md protoreflect.MessageDescriptor)
	check = func(s *huma.Schema, md protoreflect.MessageDescriptor) {
		t.Helper()
		var got, want []string
		for name := range s.Properties {
			got = append(got, name)
		}
		for i := range md.Fields().Len() {
			name := md.Fields().Get(i).Name()
			if slices.Contains(notSent[md.Name()], name) {
				continue
			}
			want = append(want, string(name))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: documented %v, Proto has %v", md.Name(), got, want)
		}
	}
	body := deref(resp.Content["application/json"].Schema)
	check(body, (&flowv1.SearchWorkItemsResponse{}).ProtoReflect().Descriptor())
	row := deref(body.Properties["items"].Items)
	check(row, (&flowv1.WorkItemRow{}).ProtoReflect().Descriptor())
	check(deref(row.Properties["pr"]), (&flowv1.WorkItemPullRequest{}).ProtoReflect().Descriptor())
	check(deref(row.Properties["subject"]), (&flowv1.ApprovalSubject{}).ProtoReflect().Descriptor())
	if !slices.Contains(body.Required, "total") || slices.Contains(body.Required, "items") || !slices.Contains(row.Required, "is_terminal") {
		t.Errorf("required: body %v, row %v", body.Required, row.Required)
	}
}

func TestMCP_SearchWorkItems_ProtoJSON(t *testing.T) {
	e := newActionEnv(t, nil)
	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: e.store, Svc: e.svc, Authz: e.authz})
	call := func(args map[string]any) string {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Name = "search_work_items"
		req.Params.Arguments = args
		res, err := tools.GetTool("search_work_items").Handler(flowauth.ContextWithIdentity(context.Background(), annIdentity), req)
		if err != nil || res.IsError {
			t.Fatalf("search_work_items %v: %v, %v", args, res, err)
		}
		return res.Content[0].(mcp.TextContent).Text
	}
	if text := call(map[string]any{"q": "nothing-has-this"}); text != protoNoItemsSample {
		t.Errorf("no match: %s, want %s", text, protoNoItemsSample)
	}
	_, rest := e.do(&annIdentity, http.MethodGet, "/v1/items?q=wi_ha_mine", "")
	if text := call(map[string]any{"q": "wi_ha_mine"}); text != string(rest) || !strings.Contains(text, `"is_terminal":false`) {
		t.Errorf("one match: %s, want the REST answer %s", text, rest)
	}
}
