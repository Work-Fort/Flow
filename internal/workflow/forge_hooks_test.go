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
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	ghadapter "github.com/Work-Fort/Flow/internal/infra/github"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
)

func TestAccessRequest_NoSelfApprovalAndAudit(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	// Idempotent second call.
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	inst := &domain.WorkflowInstance{
		ID: "ins_ar", TemplateID: BuiltinAccessRequestTemplateID, TemplateVersion: 1,
		TeamID: "team_1", Name: "access-requests",
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}

	wi := &domain.WorkItem{
		ID: "wi_ar_1", InstanceID: "ins_ar", Title: "Grant write to org/app",
		CurrentStepID: "stp_ar_requested",
		Fields:        json.RawMessage(`{"requester":"agent-alice","target_repo":"org/app","scope":"write","access_request":true}`),
	}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}

	svc := New(store, nil, evaluators.New())
	if _, err := svc.TransitionItem(ctx, TransitionRequest{
		WorkItemID: wi.ID, TransitionID: "trn_ar_submit", ActorAgentID: "agent-alice", ActorRoleID: "dev",
	}); err != nil {
		t.Fatal(err)
	}

	// Self-approval must fail with ErrPermissionDenied.
	if _, err := svc.ApproveItem(ctx, ApproveRequest{
		WorkItemID: wi.ID, AgentID: "agent-alice", Comment: "lgtm",
	}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied on self-approval, got %v", err)
	}

	// Independent approver succeeds and emits AuditEventAccessRequestApproved.
	updated, err := svc.ApproveItem(ctx, ApproveRequest{
		WorkItemID: wi.ID, AgentID: "owner-bob", Comment: "approved",
	})
	if err != nil {
		t.Fatalf("ApproveItem by bob: %v", err)
	}
	if updated.CurrentStepID != "stp_ar_approved" {
		t.Fatalf("CurrentStepID = %q, want stp_ar_approved", updated.CurrentStepID)
	}

	events, err := store.ListAuditEventsByWorkflow(ctx, "ins_ar")
	if err != nil {
		t.Fatal(err)
	}
	var sawApprove bool
	for _, ev := range events {
		if ev.Type == domain.AuditEventAccessRequestApproved && ev.AgentID == "owner-bob" {
			sawApprove = true
		}
	}
	if !sawApprove {
		t.Fatalf("expected AuditEventAccessRequestApproved, got %+v", events)
	}
}

func TestDualForgeSDLC_PublishOpenPRIdempotencyAndSync(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	var publishCalls atomic.Int32
	var createPRCalls atomic.Int32
	var closeIssueCalls atomic.Int32
	var prMerged atomic.Bool
	var prClosed atomic.Bool

	combineSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/repos/org/app/upstream/publish" {
			publishCalls.Add(1)
			_ = json.NewEncoder(w).Encode(domain.PublishBranchResult{
				Branch: "feat/add-cli", Commit: "deadbeef123", UpstreamBranch: "feat/add-cli",
				UpstreamURL: "https://github.com/org/app.git",
			})
			return
		}
		// Upstream PR reads go through Combine when it offers the API.
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/repos/org/app/upstream/prs/77" {
			state := "open"
			if prClosed.Load() {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 77, "title": "Add CLI", "state": state, "merged": prMerged.Load(),
				"url": "https://github.com/org/app/pull/77", "source_branch": "feat/add-cli",
				"target_branch": "master", "head_sha": "deadbeef123",
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer combineSrv.Close()

	githubSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/org/app/pulls":
			createPRCalls.Add(1)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 77, "title": "Add CLI", "state": "open", "merged": false,
				"html_url": "https://github.com/org/app/pull/77",
				"head":     map[string]any{"ref": "feat/add-cli", "sha": "deadbeef123"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/org/app/pulls/77":
			state := "open"
			if prClosed.Load() {
				state = "closed"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"number": 77, "title": "Add CLI", "state": state, "merged": prMerged.Load(),
				"html_url": "https://github.com/org/app/pull/77",
				"head":     map[string]any{"ref": "feat/add-cli", "sha": "deadbeef123"},
				"base":     map[string]any{"ref": "master"},
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/org/app/issues/10":
			closeIssueCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 10, "state": "closed"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer githubSrv.Close()

	comb, _ := combine.New(combine.Config{BaseURL: combineSrv.URL})
	gh, _ := ghadapter.New(ghadapter.Config{APIBaseURL: githubSrv.URL})
	reg := domain.NewForgeRegistry()
	reg.Register(comb)
	reg.Register(gh)

	inst := &domain.WorkflowInstance{
		ID: "ins_df", TemplateID: BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "team_1", Name: "sdlc",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_comb", InstanceID: "ins_df", AdapterType: "combine", Config: json.RawMessage(`{"repo":"org/app"}`)},
			{ID: "ic_gh", InstanceID: "ins_df", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/app","default_base":"master","auto_close_on_pr_merge":true}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}

	wi := &domain.WorkItem{
		ID: "wi_df_1", InstanceID: "ins_df", Title: "Add CLI", CurrentStepID: "stp_df_publish_gate",
		Fields: json.RawMessage(`{"combine_branch":"feat/add-cli","github_issue_number":10}`),
	}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}

	svc := New(store, nil, evaluators.New()).WithForges(reg)
	afterApprove, err := svc.ApproveItem(ctx, ApproveRequest{WorkItemID: wi.ID, AgentID: "reviewer", Comment: "ship"})
	if err != nil {
		t.Fatalf("ApproveItem: %v", err)
	}
	if afterApprove.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("CurrentStepID = %q, want stp_df_github_pr_open", afterApprove.CurrentStepID)
	}
	if publishCalls.Load() != 1 || createPRCalls.Load() != 1 {
		t.Fatalf("publishCalls=%d createPRCalls=%d, want 1/1", publishCalls.Load(), createPRCalls.Load())
	}

	// Re-firing open_pr hook directly must be idempotent because external_link already exists.
	tmpl, _ := store.GetTemplate(ctx, BuiltinDualForgeSDLCTemplateID)
	sLoadedInst, _ := store.GetInstance(ctx, "ins_df")
	if err := svc.fireForgeHook(ctx, sLoadedInst, tmpl.IntegrationHooks[1], afterApprove, hookOverrides{}); err != nil {
		t.Fatal(err)
	}
	if createPRCalls.Load() != 1 {
		t.Fatalf("expected idempotent open_pr skip, createPRCalls=%d", createPRCalls.Load())
	}

	// Unmerged close must NOT transition to done.
	prClosed.Store(true)
	prMerged.Store(false)
	afterClosed, transitioned, err := svc.SyncGitHubPullRequest(ctx, wi.ID, "system:github-sync")
	if err != nil || transitioned {
		t.Fatalf("expected no transition on unmerged close, transitioned=%v err=%v", transitioned, err)
	}
	if afterClosed.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("CurrentStepID = %q, want stp_df_github_pr_open", afterClosed.CurrentStepID)
	}

	// Merged PR with opt-in auto_close_on_pr_merge moves to done, closes linked issue, and records actor.
	prMerged.Store(true)
	afterMerge, transitioned, err := svc.SyncGitHubPullRequest(ctx, wi.ID, "system:github-sync")
	if err != nil || !transitioned {
		t.Fatalf("expected transition on merged PR, transitioned=%v err=%v", transitioned, err)
	}
	if afterMerge.CurrentStepID != "stp_df_done" || closeIssueCalls.Load() != 1 {
		t.Fatalf("step=%q closeIssueCalls=%d", afterMerge.CurrentStepID, closeIssueCalls.Load())
	}
	hist, _ := store.GetTransitionHistory(ctx, wi.ID)
	if len(hist) == 0 || hist[len(hist)-1].TriggeredBy != "system:github-sync" {
		t.Fatalf("history = %+v", hist)
	}
}
