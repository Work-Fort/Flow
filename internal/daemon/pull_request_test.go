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
	ghadapter "github.com/Work-Fort/Flow/internal/infra/github"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestWorkItemPR_RESTAndMCP drives both endpoints and both tools through the
// real GitHub adapter, as a caller with and without work_item:write.
func TestWorkItemPR_RESTAndMCP(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	pr := map[string]any{"number": 5, "title": "Old", "body": "internal", "state": "open", "merged": false}
	writes := 0
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/org/app/pulls/5":
		case "PATCH /repos/org/app/pulls/5":
			writes++
			_ = json.NewDecoder(r.Body).Decode(&pr)
		case "POST /repos/org/app/issues/5/comments":
			writes++
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(pr)
	}))
	defer gh.Close()
	adapter, err := ghadapter.New(ghadapter.Config{APIBaseURL: gh.URL})
	if err != nil {
		t.Fatal(err)
	}
	forges := domain.NewForgeRegistry()
	forges.Register(adapter)

	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_pr", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "sdlc",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkItem(ctx, &domain.WorkItem{
		ID: "wi_pr", InstanceID: "ins_pr", Title: "Public", CurrentStepID: "stp_df_github_pr_open",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID: "wi_pr", ServiceType: "pull_request", Adapter: "github", ExternalID: "org/app#5",
	}); err != nil {
		t.Fatal(err)
	}

	keys := map[string]string{}
	for _, who := range []string{"lead", "reader"} {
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
		{"project": "*", "principals": ["lead"], "capabilities": ["work_item:read", "work_item:write"]},
		{"project": "*", "principals": ["reader"], "capabilities": ["work_item:read"]},
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, polPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer pol.Close()
	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService(), Forges: forges})

	post := func(who, action, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/items/wi_pr/"+action, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+keys[who])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		return rr
	}
	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{
		Store: store, Svc: workflow.New(store, nil, evaluators.New()).WithForges(forges), Authz: NewAuthzService(store, pol),
	})
	call := func(who, tool string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Arguments = args
		res, err := tools.GetTool(tool).Handler(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: who, Username: who}), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	// Without work_item:write nothing reaches GitHub.
	for action, body := range map[string]string{"update-pr": `{}`, "close-pr": `{"comment":"x"}`} {
		if rr := post("reader", action, body); rr.Code != http.StatusForbidden {
			t.Errorf("reader %s = %d, want 403", action, rr.Code)
		}
	}
	if !call("reader", "update_work_item_pr", map[string]any{"id": "wi_pr"}).IsError ||
		!call("reader", "close_work_item_pr", map[string]any{"id": "wi_pr", "comment": "x"}).IsError {
		t.Error("reader could use the MCP tools")
	}
	if writes != 0 {
		t.Fatalf("GitHub writes = %d, want 0", writes)
	}

	// Approving a commit goes by the authenticated caller, over REST and MCP.
	head := strings.Repeat("a", 40)
	pr["head"] = map[string]any{"sha": head}
	body := `{"commit":"` + head + `"}`
	if rr := post("reader", "approve", body); rr.Code != http.StatusForbidden {
		t.Errorf("reader approve commit = %d, want 403", rr.Code)
	}
	if rr := post("lead", "approve", `{"commit":""}`); rr.Code != http.StatusBadRequest {
		t.Errorf("approve empty commit = %d, want 400", rr.Code)
	}
	if rr := post("lead", "approve", `{"commit":"`+strings.Repeat("b", 40)+`"}`); rr.Code != http.StatusConflict {
		t.Errorf("approve stale commit = %d, want 409", rr.Code)
	}
	if rr := post("lead", "approve", body); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"approved_commit":"`+head+`"`) {
		t.Errorf("approve commit = %d %s", rr.Code, rr.Body)
	}
	head = strings.Repeat("c", 40)
	pr["head"] = map[string]any{"sha": head}
	if !call("reader", "approve_work_item", map[string]any{"id": "wi_pr", "agent_id": "lead", "commit": head}).IsError {
		t.Error("reader approved a commit over MCP")
	}
	if res := call("lead", "approve_work_item", map[string]any{"id": "wi_pr", "agent_id": "lead", "commit": head}); res.IsError {
		t.Errorf("MCP approve commit: %+v", res.Content)
	}
	if w, err := store.GetWorkItem(ctx, "wi_pr"); err != nil || w.ApprovedCommit != head {
		t.Errorf("approved = %+v, err=%v", w, err)
	}
	if writes != 0 {
		t.Fatalf("approving a commit wrote to GitHub %d times", writes)
	}

	if res := call("lead", "update_work_item_pr", map[string]any{"id": "wi_pr", "dry_run": true}); res.IsError || writes != 0 {
		t.Fatalf("MCP dry run: %+v writes=%d", res.Content, writes)
	}
	rr := post("lead", "update-pr", `{}`)
	if rr.Code != http.StatusOK || pr["title"] != "Public" || pr["body"] != "Public\n\nWork item: wi_pr" {
		t.Fatalf("update-pr = %d %s, pr=%v", rr.Code, rr.Body, pr)
	}
	if rr := post("lead", "close-pr", `{}`); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("close-pr without comment = %d, want 422", rr.Code)
	}
	if res := call("lead", "close_work_item_pr", map[string]any{"id": "wi_pr", "comment": "Superseded"}); res.IsError || pr["state"] != "closed" {
		t.Fatalf("MCP close: %+v pr=%v", res.Content, pr)
	}
	pr["merged"] = true
	if rr := post("lead", "close-pr", `{"comment":"x"}`); rr.Code != http.StatusConflict {
		t.Fatalf("close merged PR = %d, want 409", rr.Code)
	}
}
