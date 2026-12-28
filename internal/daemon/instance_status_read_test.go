// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// A caller with instance:read but not work_item:read gets the instance and
// no work items, over MCP get_instance_status and REST rule-runs.
func TestInstanceStatusNeedsWorkItemRead(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_s", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "sdlc",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{
		ID: "wi_s", InstanceID: "ins_s", Title: "Secret title", CurrentStepID: "stp_df_in_progress",
	}); err != nil {
		t.Fatal(err)
	}
	run := &domain.RuleRun{InstanceID: "ins_s", RuleKey: "r", EventID: "item.created:wi_s", Trigger: "item.created", Status: domain.RuleRunPending}
	if ok, err := store.ClaimRuleRun(ctx, run, nil); err != nil || !ok {
		t.Fatalf("claim run: %v %v", ok, err)
	}
	run.Status, run.ItemIDs, run.Error = domain.RuleRunFailed, []string{"wi_s"}, "wi_s could not be moved"
	run.Warnings = []string{"wi_s was not posted"}
	if err := store.FinishRuleRun(ctx, run); err != nil {
		t.Fatal(err)
	}

	keys := map[string]string{}
	for _, who := range []string{"both", "inst-only"} {
		plain, id, hash, err := flowauth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: who, Principal: who, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		keys[who] = plain
	}
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{"flow": [
		{"project": "*", "principals": ["both"], "capabilities": ["instance:read", "work_item:read"]},
		{"project": "*", "principals": ["inst-only"], "capabilities": ["instance:read"]},
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, polPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer pol.Close()

	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: store, Authz: NewAuthzService(store, pol)})
	status := func(who string) map[string]json.RawMessage {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Arguments = map[string]any{"id": "ins_s"}
		res, err := tools.GetTool("get_instance_status").Handler(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: who, Username: who}), req)
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %+v", who, err, res)
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	both := status("both")
	if !strings.Contains(string(both["by_step"]), "Secret title") || both["work_items_omitted"] != nil {
		t.Errorf("caller with both: %v", both)
	}
	only := status("inst-only")
	if only["instance"] == nil || only["by_step"] != nil || only["work_items_omitted"] == nil {
		t.Errorf("instance:read only: %v", only)
	}
	for k, v := range only {
		if strings.Contains(string(v), "Secret title") || strings.Contains(string(v), "wi_s") {
			t.Errorf("instance:read only sees an item in %s: %s", k, v)
		}
	}

	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService()})
	runs := func(who string) []ruleRunResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/instances/ins_s/rule-runs", nil)
		req.Header.Set("Authorization", "Bearer "+keys[who])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s rule-runs = %d %s", who, rr.Code, rr.Body)
		}
		var out []ruleRunResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if r := runs("both"); len(r) != 1 || len(r[0].ItemIDs) != 1 || r[0].EventID == "" || r[0].Error == "" || len(r[0].Warnings) != 1 {
		t.Errorf("caller with both: %+v", r)
	}
	retry := func(who, id string) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/instances/ins_s/rule-runs/"+id+"/retry", nil)
		req.Header.Set("Authorization", "Bearer "+keys[who])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		return rr.Code
	}
	if code := retry("both", run.ID); code != http.StatusForbidden {
		t.Errorf("retry without instance:write = %d", code)
	}
	if r := runs("inst-only"); len(r) != 1 || r[0].RuleKey != "r" || len(r[0].ItemIDs) != 0 || r[0].EventID != "" || r[0].Error != "" || len(r[0].Warnings) != 0 {
		t.Errorf("instance:read only: %+v", r)
	}
}
