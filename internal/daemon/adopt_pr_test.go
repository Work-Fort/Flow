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
	"github.com/Work-Fort/Flow/internal/infra/combine"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// TestAdoptPR_RESTAndMCP adopts PRs through Combine's upstream PR API via the
// REST endpoint and the MCP tool, as callers with and without work_item:write.
func TestAdoptPR_RESTAndMCP(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	reads := 0
	comb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n string
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/repos/app/upstream/prs/42":
			n = "42"
		case "GET /api/v1/repos/app/upstream/prs/43":
			n = "43"
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","error":"no such pull request"}`))
			return
		}
		reads++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": json.Number(n), "title": "Bump lib", "body": "untrusted", "state": "open",
			"author": "dependabot[bot]", "author_association": "NONE", "source_branch": "dependabot/lib",
			"target_branch": "master", "head_sha": strings.Repeat("b", 40), "url": "https://github.com/org/app/pull/" + n,
		})
	}))
	defer comb.Close()
	adapter, err := combine.New(combine.Config{BaseURL: comb.URL})
	if err != nil {
		t.Fatal(err)
	}
	forges := domain.NewForgeRegistry()
	forges.Register(adapter)

	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_ad", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_ad_c", InstanceID: "ins_ad", AdapterType: "combine", Config: json.RawMessage(`{"repo":"app"}`)},
			{ID: "ic_ad_g", InstanceID: "ins_ad", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/app"}`)},
		},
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

	post := func(who, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/instances/ins_ad/adopt-pr", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+keys[who])
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		return rr
	}
	type adoptBody struct {
		WorkItem       workItemResponse `json:"work_item"`
		AlreadyAdopted bool             `json:"already_adopted"`
	}
	decode := func(rr *httptest.ResponseRecorder) adoptBody {
		t.Helper()
		var b adoptBody
		if err := json.Unmarshal(rr.Body.Bytes(), &b); err != nil {
			t.Fatalf("decode %s: %v", rr.Body.String(), err)
		}
		return b
	}

	if rr := post("reader", `{"pr_number":42}`); rr.Code != http.StatusForbidden || reads != 0 {
		t.Fatalf("reader = %d (reads %d), want 403", rr.Code, reads)
	}
	if rr := post("lead", `{"pr_number":0}`); rr.Code != http.StatusUnprocessableEntity && rr.Code != http.StatusBadRequest {
		t.Fatalf("pr_number 0 = %d", rr.Code)
	}

	rr := post("lead", `{"pr_number":42,"priority":"high"}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("adopt = %d %s", rr.Code, rr.Body.String())
	}
	first := decode(rr)
	if first.AlreadyAdopted || first.WorkItem.CurrentStepID != "stp_df_github_pr_open" || first.WorkItem.ApprovedCommit != "" ||
		first.WorkItem.Priority != "high" || strings.Contains(first.WorkItem.Description, "untrusted") {
		t.Fatalf("adopted = %+v", first)
	}

	rr = post("lead", `{"pr_number":42}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("again = %d %s", rr.Code, rr.Body.String())
	}
	if again := decode(rr); !again.AlreadyAdopted || again.WorkItem.ID != first.WorkItem.ID {
		t.Fatalf("again = %+v", again)
	}

	if rr := post("lead", `{"pr_number":99}`); rr.Code != http.StatusBadGateway {
		t.Fatalf("missing pr = %d %s", rr.Code, rr.Body.String())
	}

	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{
		Store: store, Svc: workflow.New(store, nil, evaluators.New()).WithForges(forges), Authz: NewAuthzService(store, pol),
	})
	call := func(who string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		var req mcp.CallToolRequest
		req.Params.Arguments = args
		res, err := tools.GetTool("adopt_pull_request").Handler(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: who, Username: who}), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if !call("reader", map[string]any{"instance_id": "ins_ad", "pr_number": float64(43)}).IsError {
		t.Fatal("reader could adopt via MCP")
	}
	res := call("lead", map[string]any{"instance_id": "ins_ad", "pr_number": float64(43), "title": "Lib 2"})
	if res.IsError {
		t.Fatalf("mcp adopt: %+v", res.Content)
	}
	text := res.Content[0].(mcp.TextContent).Text
	if !strings.Contains(text, `"already_adopted": false`) && !strings.Contains(text, `"already_adopted":false`) || !strings.Contains(text, "Lib 2") {
		t.Fatalf("mcp result = %s", text)
	}
}
