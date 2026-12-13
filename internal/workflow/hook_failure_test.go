// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/combine"
	ghadapter "github.com/Work-Fort/Flow/internal/infra/github"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

// dualForgeFixture wires the builtin dual-forge-sdlc template against fake
// Combine and GitHub servers. failPR controls whether POST /pulls fails.
type dualForgeFixture struct {
	store        domain.Store
	svc          *Service
	publishCalls atomic.Int32
	createPR     atomic.Int32
	mergeCalls   atomic.Int32
	failPR       atomic.Bool
	failMerge    atomic.Bool
	lastMergeSHA atomic.Value
}

func newDualForgeFixture(t *testing.T, workItemStep string) *dualForgeFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	f := &dualForgeFixture{store: store}
	f.lastMergeSHA.Store("")

	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/upstream/publish" {
			f.publishCalls.Add(1)
			_ = json.NewEncoder(w).Encode(domain.PublishBranchResult{
				Branch: "feat/x", Commit: "c0ffee", UpstreamBranch: "feat/x",
				UpstreamURL: "https://github.com/org/app.git",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(combineSrv.Close)

	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/app/pulls":
			if f.failPR.Load() {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"message":"upstream exploded"}`))
				return
			}
			f.createPR.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 5, "title": "X", "state": "open", "merged": false,
				"html_url": "https://github.com/org/app/pull/5",
				"head":     map[string]any{"ref": "feat/x", "sha": "c0ffee"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/repos/org/app/pulls/5/merge":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if sha, _ := body["sha"].(string); sha != "" {
				f.lastMergeSHA.Store(sha)
			}
			if f.failMerge.Load() {
				w.WriteHeader(http.StatusMethodNotAllowed)
				_, _ = w.Write([]byte(`{"message":"Required status check \"ci\" is failing"}`))
				return
			}
			f.mergeCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": "m3rg3d", "merged": true, "message": "Pull Request successfully merged"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/org/app/issues/10":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 10, "state": "closed"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(githubSrv.Close)

	comb, _ := combine.New(combine.Config{BaseURL: combineSrv.URL})
	gh, _ := ghadapter.New(ghadapter.Config{APIBaseURL: githubSrv.URL})
	reg := domain.NewForgeRegistry()
	reg.Register(comb)
	reg.Register(gh)

	inst := &domain.WorkflowInstance{
		ID: "ins_hf", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "team_1", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_hf_comb", InstanceID: "ins_hf", AdapterType: "combine", Config: json.RawMessage(`{"repo":"org/app"}`)},
			{ID: "ic_hf_gh", InstanceID: "ins_hf", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/app","default_base":"master"}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	wi := &domain.WorkItem{
		ID: "wi_hf", InstanceID: "ins_hf", Title: "X", CurrentStepID: workItemStep,
		Fields: json.RawMessage(`{"combine_branch":"feat/x","github_issue_number":10}`),
	}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}
	f.svc = New(store, nil).WithForges(reg)
	return f
}

func auditTypes(t *testing.T, store domain.Store, workflowID string) map[domain.AuditEventType]int {
	t.Helper()
	evs, err := store.ListAuditEventsByWorkflow(context.Background(), workflowID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[domain.AuditEventType]int{}
	for _, e := range evs {
		out[e.Type]++
	}
	return out
}

// TestDualForge_OpenPRFailureDoesNotStrandItem covers the hooks.go dead-end:
// a failed open_pr must leave the item at publish_gate (not github_pr_open),
// record last_hook_error + a forge_hook_failed audit event, and a second
// approval must retry and advance, clearing the error.
func TestDualForge_OpenPRFailureDoesNotStrandItem(t *testing.T) {
	ctx := context.Background()
	f := newDualForgeFixture(t, "stp_df_publish_gate")
	f.failPR.Store(true)

	_, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_hf", AgentID: "reviewer", Comment: "ship"})
	if !errors.Is(err, domain.ErrHookFailed) {
		t.Fatalf("ApproveItem err = %v, want ErrHookFailed", err)
	}
	got, _ := f.store.GetWorkItem(ctx, "wi_hf")
	if got.CurrentStepID != "stp_df_publish_gate" {
		t.Fatalf("CurrentStepID = %q, want stp_df_publish_gate (no dead-end advance)", got.CurrentStepID)
	}
	if stringField(got.Fields, "last_hook_error") == "" {
		t.Fatal("expected last_hook_error to be recorded")
	}
	if hist, _ := f.store.GetTransitionHistory(ctx, "wi_hf"); len(hist) != 0 {
		t.Fatalf("expected no transition history, got %+v", hist)
	}
	if n := auditTypes(t, f.store, "ins_hf")[domain.AuditEventForgeHookFailed]; n != 1 {
		t.Fatalf("forge_hook_failed audit events = %d, want 1", n)
	}

	// Retry: GitHub recovers, approving again re-runs the blocking hooks.
	f.failPR.Store(false)
	after, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_hf", AgentID: "reviewer", Comment: "retry"})
	if err != nil {
		t.Fatalf("retry ApproveItem: %v", err)
	}
	if after.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("CurrentStepID = %q, want stp_df_github_pr_open", after.CurrentStepID)
	}
	if stringField(after.Fields, "last_hook_error") != "" {
		t.Fatalf("last_hook_error not cleared: %q", stringField(after.Fields, "last_hook_error"))
	}
	if f.createPR.Load() != 1 {
		t.Fatalf("createPR = %d, want 1", f.createPR.Load())
	}
	if int64Field(after.Fields, "github_pr_number") != 5 {
		t.Fatalf("github_pr_number = %d, want 5", int64Field(after.Fields, "github_pr_number"))
	}
}
