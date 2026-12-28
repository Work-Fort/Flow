// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2/humatest"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Project-scoped principals list only the projects and instances they may
// read; wildcard principals list all of them (#flow#854).
func TestListProjectsAndInstancesScopedPerProject(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	_ = store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_sdlc", Name: "sdlc"})
	for _, p := range []struct{ id, name string }{{"prj_flow", "flow"}, {"prj_hive", "hive"}, {"prj_other", "other"}} {
		if err := store.CreateProject(ctx, &domain.Project{ID: p.id, Name: p.name, ChannelName: "#" + p.name, VocabularyID: "voc_sdlc"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, in := range []struct{ id, project string }{{"ins_flow", "prj_flow"}, {"ins_flow2", "prj_flow"}, {"ins_hive", "prj_hive"}, {"ins_other", "prj_other"}, {"ins_unbound", ""}} {
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: in.id, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1, TeamID: "t", Name: in.id, ProjectID: in.project,
		}); err != nil {
			t.Fatal(err)
		}
	}

	keys := map[string]string{}
	for _, k := range []struct{ who, project string }{{"admin", ""}, {"named", ""}, {"byid", ""}, {"selfie", "flow"}, {"nobody", ""}} {
		plain, id, hash, err := flowauth.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateAPIKey(ctx, &domain.APIKey{ID: id, Name: k.who, Principal: k.who, Project: k.project, KeyHash: hash}); err != nil {
			t.Fatal(err)
		}
		keys[k.who] = plain
	}
	polPath := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(polPath, []byte(`{"flow": [
		{"project": "*", "principals": ["admin"], "capabilities": ["project:read", "instance:read"]},
		{"project": "flow", "principals": ["named"], "capabilities": ["project:read", "instance:read"]},
		{"project": "prj_hive", "principals": ["byid"], "capabilities": ["project:read", "instance:read"]},
		{"project": "self", "principals": ["selfie"], "capabilities": ["project:read", "instance:read"]},
		{"project": "*", "principals": ["nobody"], "capabilities": ["audit:read"]},
	]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, polPath, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer pol.Close()
	srv, _ := NewServer(ServerConfig{Evaluators: evaluators.New(), Store: store, Policy: pol, Health: NewHealthService()})

	get := func(path, who string) (int, string, []string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if who != "" {
			req.Header.Set("Authorization", "Bearer "+keys[who])
		}
		rr := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			return rr.Code, rr.Body.String(), nil
		}
		var items []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &items); err != nil {
			t.Fatalf("%s as %s: decode %s: %v", path, who, rr.Body.String(), err)
		}
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		sort.Strings(ids)
		return rr.Code, strings.TrimSpace(rr.Body.String()), ids
	}

	for _, path := range []string{"/v1/projects", "/v1/instances"} {
		if code, _, _ := get(path, ""); code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s = %d, want 401", path, code)
		}
	}

	cases := []struct {
		who       string
		projects  []string
		instances []string
	}{
		{"admin", []string{"prj_flow", "prj_hive", "prj_other"}, []string{"ins_flow", "ins_flow2", "ins_hive", "ins_other", "ins_unbound"}},
		{"named", []string{"prj_flow"}, []string{"ins_flow", "ins_flow2"}},
		{"byid", []string{"prj_hive"}, []string{"ins_hive"}},
		{"selfie", []string{"prj_flow"}, []string{"ins_flow", "ins_flow2"}},
		{"nobody", []string{}, []string{}},
	}
	for _, c := range cases {
		code, body, ids := get("/v1/projects", c.who)
		if code != http.StatusOK || !reflect.DeepEqual(ids, c.projects) {
			t.Errorf("%s GET /v1/projects = %d %v (%s), want %v", c.who, code, ids, body, c.projects)
		}
		if len(c.projects) == 0 && body != "[]" {
			t.Errorf("%s GET /v1/projects body = %s, want []", c.who, body)
		}
		code, body, ids = get("/v1/instances", c.who)
		if code != http.StatusOK || !reflect.DeepEqual(ids, c.instances) {
			t.Errorf("%s GET /v1/instances = %d %v (%s), want %v", c.who, code, ids, body, c.instances)
		}
		if len(c.instances) == 0 && body != "[]" {
			t.Errorf("%s GET /v1/instances body = %s, want []", c.who, body)
		}
	}

	// Direct handler calls without the auth middleware still refuse a caller
	// with no identity.
	authz := NewAuthzService(store, pol)
	_, api := humatest.New(t)
	registerProjectRoutes(api, store, "", nil, true, authz)
	registerInstanceRoutes(api, store, workflow.New(store, nil, evaluators.New()), authz)
	for _, path := range []string{"/v1/projects", "/v1/instances"} {
		if resp := api.Get(path); resp.Code != http.StatusForbidden {
			t.Errorf("direct %s without identity = %d, want 403", path, resp.Code)
		}
	}

	// MCP list_instances filters the same way.
	tools := server.NewMCPServer("test", "1.0")
	RegisterTools(tools, MCPDeps{Store: store, Svc: workflow.New(store, nil, evaluators.New()), Authz: authz})
	list := func(ctx context.Context) *mcp.CallToolResult {
		t.Helper()
		res, err := tools.GetTool("list_instances").Handler(ctx, mcp.CallToolRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if !list(ctx).IsError {
		t.Error("MCP list_instances without identity succeeded")
	}
	for _, c := range []struct {
		who  string
		want []string
	}{{"named", []string{"ins_flow", "ins_flow2"}}, {"byid", []string{"ins_hive"}}, {"admin", cases[0].instances}, {"nobody", []string{}}} {
		res := list(flowauth.ContextWithIdentity(ctx, flowauth.Identity{Subject: c.who, Username: c.who}))
		if res.IsError {
			t.Fatalf("MCP list_instances as %s: %+v", c.who, res.Content)
		}
		var items []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &items); err != nil {
			t.Fatal(err)
		}
		ids := []string{}
		for _, it := range items {
			ids = append(ids, it.ID)
		}
		sort.Strings(ids)
		if !reflect.DeepEqual(ids, c.want) {
			t.Errorf("MCP list_instances as %s = %v, want %v", c.who, ids, c.want)
		}
	}
}
