// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestPinnedGateRoutes checks that an agent with every capability can't decide at
// a gate for people, weaken it, or drop a link that waits for it, by any route,
// and that the person the gate names can.
func TestPinnedGateRoutes(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		ctx := context.Background()
		mgr, err := policy.NewManager(ctx, store, nil, []string{"root"})
		if err != nil {
			t.Fatal(err)
		}
		offline := policy.Change{Caller: policy.Caller{Name: "cli", Offline: true}, Source: policy.RevisionImport}
		if _, err := mgr.Replace(ctx, offline, &policy.Policy{Flow: []policy.Rule{{Project: "*", Principals: []string{"ag-lead", "flow-lead", "kaz", "sub-kaz", "ann", "sub-ann"},
			Capabilities: []string{"policy:operate", "template:read", "template:write", "instance:read", "instance:write", "work_item:read", "work_item:write", "work_item:transition"}}}}); err != nil {
			t.Fatal(err)
		}
		authz := NewAuthzService(store, mgr)
		svc := workflow.New(store, nil, evaluators.New()).WithPrincipals(&fakeDirectory{list: []domain.Principal{
			{Kind: "user", Principal: "sub-kaz", Username: "kaz", Enabled: true},
			{Kind: "user", Principal: "sub-ann", Username: "ann", Enabled: true},
			{Kind: "agent", Principal: "ag-lead", Username: "flow-lead", Enabled: true},
		}})
		mux := http.NewServeMux()
		api := humago.New(mux, huma.DefaultConfig("test", "1"))
		registerTemplateRoutes(api, store, svc, authz)
		registerWorkItemRoutes(api, store, svc, authz)
		registerTransitionRoutes(api, svc, authz)
		registerApprovalRoutes(api, store, svc, authz)

		kaz := flowauth.Identity{Issuer: "https://id.example.com", Subject: "sub-kaz", Username: "kaz", AuthMethod: "oidc"}
		ann := flowauth.Identity{Issuer: "https://id.example.com", Subject: "sub-ann", Username: "ann", AuthMethod: "oidc"}
		lead := flowauth.Identity{Subject: "ag-lead", Username: "flow-lead", AuthMethod: "mtls"}
		root := flowauth.Identity{Subject: "root", Username: "root", AuthMethod: "key"}
		keyAsKaz := flowauth.Identity{Subject: "kaz", Username: "kaz", AuthMethod: "key"}
		tokenAsKaz := kaz
		tokenAsKaz.Agent = true
		do := func(id flowauth.Identity, method, path string, body any, want int) string {
			t.Helper()
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req.WithContext(flowauth.ContextWithIdentity(req.Context(), id)))
			if rec.Code != want {
				t.Fatalf("%s %s as %s (%s) = %d, want %d: %s", method, path, id.Username, id.AuthMethod, rec.Code, want, rec.Body)
			}
			return rec.Body.String()
		}

		if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_p", Key: "pinned", Name: "pinned", Version: 1}); err != nil {
			t.Fatal(err)
		}
		template := func(approval map[string]any) map[string]any {
			return map[string]any{
				"steps": []map[string]any{
					{"id": "p_draft", "key": "draft", "name": "Draft", "type": "task", "position": 0},
					{"id": "p_gate", "key": "gate", "name": "Gate", "type": "gate", "position": 1, "approval": approval},
					{"id": "p_done", "key": "done", "name": "Done", "type": "task", "position": 2},
				},
				"transitions": []map[string]any{
					{"id": "p_submit", "key": "submit", "name": "Submit", "from_step_id": "p_draft", "to_step_id": "p_gate"},
					{"id": "p_approve", "key": "approve", "name": "Approve", "from_step_id": "p_gate", "to_step_id": "p_done"},
					{"id": "p_reject", "key": "reject", "name": "Reject", "from_step_id": "p_gate", "to_step_id": "p_draft"},
				},
			}
		}
		gate := func(change map[string]any) map[string]any {
			a := map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": "", "rejection_step_id": "p_draft", "human_only": true, "allowed_approvers": []string{"kaz"}}
			for k, v := range change {
				a[k] = v
			}
			return template(a)
		}
		// An agent may make a gate stricter, and only that.
		do(lead, "PATCH", "/v1/templates/tpl_p", gate(nil), http.StatusOK)
		if got := do(lead, "GET", "/v1/templates/tpl_p", nil, http.StatusOK); !strings.Contains(got, `"human_only":true`) || !strings.Contains(got, `"allowed_approvers":["kaz"]`) {
			t.Fatalf("template = %s", got)
		}
		do(lead, "PATCH", "/v1/templates/tpl_p", gate(map[string]any{"allowed_approvers": []string{"kaz", "KAZ"}}), http.StatusUnprocessableEntity)
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_p", Key: "p", TemplateID: "tpl_p", TemplateVersion: 1, TeamID: "t", Name: "p"}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"wi_up", "wi_down", "wi_down2"} {
			if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_p", Title: id, CurrentStepID: "p_draft"}); err != nil {
				t.Fatal(err)
			}
		}
		do(lead, "POST", "/v1/items/wi_up/transition", map[string]any{"transition_id": "p_submit"}, http.StatusOK)
		for _, id := range []flowauth.Identity{lead, root} {
			do(id, "PATCH", "/v1/templates/tpl_p", gate(map[string]any{"human_only": false}), http.StatusForbidden)
			do(id, "PATCH", "/v1/templates/tpl_p", gate(map[string]any{"allowed_approvers": []string{"flow-lead"}}), http.StatusForbidden)
			do(id, "DELETE", "/v1/templates/tpl_p", nil, http.StatusForbidden)
		}

		link := func(typ string) map[string]any {
			return map[string]any{"adapter": "flow", "service_type": typ, "external_id": "wi_up"}
		}
		if got := do(lead, "POST", "/v1/items/wi_down/links", link("required_approval"), http.StatusOK); !strings.Contains(got, `"required_approval":true`) {
			t.Fatalf("link = %s", got)
		}
		do(lead, "PATCH", "/v1/items/wi_down2", map[string]any{"depends_on": []string{"wi_up"}}, http.StatusOK)
		for _, id := range []flowauth.Identity{lead, root, keyAsKaz, tokenAsKaz, ann} {
			for _, typ := range []string{"blocked_by", "required_approval"} {
				do(id, "DELETE", "/v1/items/wi_down/links?adapter=flow&external_id=wi_up&service_type="+typ, nil, http.StatusForbidden)
			}
			do(id, "DELETE", "/v1/items/wi_up/links?adapter=flow&external_id=wi_down&service_type=blocks", nil, http.StatusForbidden)
			do(id, "PATCH", "/v1/items/wi_down2", map[string]any{"remove_depends_on": []string{"wi_up"}}, http.StatusForbidden)
			do(id, "POST", "/v1/items/wi_up/approve", map[string]any{"agent_id": "kaz"}, http.StatusForbidden)
			do(id, "POST", "/v1/items/wi_up/reject", map[string]any{"agent_id": "kaz"}, http.StatusForbidden)
		}
		if got := do(lead, "POST", "/v1/items/wi_down/transition", map[string]any{"transition_id": "p_submit"}, http.StatusConflict); !strings.Contains(got, "wi_up") {
			t.Errorf("the refusal doesn't name the open approval: %s", got)
		}

		tools := server.NewMCPServer("test", "1")
		RegisterTools(tools, MCPDeps{Store: store, Svc: svc, Authz: authz})
		for _, tool := range []string{"approve_work_item", "reject_work_item"} {
			req := mcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"id": "wi_up", "agent_id": "kaz"}
			res, err := tools.GetTool(tool).Handler(flowauth.ContextWithIdentity(ctx, lead), req)
			if err != nil || !res.IsError || !strings.Contains(fmt.Sprint(res.Content), "permission denied") {
				t.Errorf("%s = %+v, %v; want permission denied", tool, res, err)
			}
		}

		// The person the gate names: removes a link, which approves nothing.
		do(kaz, "PATCH", "/v1/items/wi_down2", map[string]any{"remove_depends_on": []string{"wi_up"}}, http.StatusOK)
		events, err := store.ListAuditEventsFiltered(ctx, domain.AuditFilter{EventType: string(domain.AuditEventRequiredApprovalRemoved)})
		if err != nil || len(events) != 1 || events[0].AgentID != "kaz" {
			t.Fatalf("audit = %+v, %v", events, err)
		}
		do(lead, "POST", "/v1/items/wi_down2/transition", map[string]any{"transition_id": "p_submit"}, http.StatusOK)
		do(lead, "POST", "/v1/items/wi_down/transition", map[string]any{"transition_id": "p_submit"}, http.StatusConflict)
		do(kaz, "POST", "/v1/items/wi_up/approve", map[string]any{}, http.StatusOK)
		do(lead, "POST", "/v1/items/wi_down/transition", map[string]any{"transition_id": "p_submit"}, http.StatusOK)
		do(kaz, "PATCH", "/v1/templates/tpl_p", gate(map[string]any{"human_only": false}), http.StatusOK)
	})
}
