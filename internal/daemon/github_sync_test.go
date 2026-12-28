// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	ghadapter "github.com/Work-Fort/Flow/internal/infra/github"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func TestGitHubReconciler_PollsOpenPRAndSkipsMerged(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"number": 88, "state": "closed", "merged": true,
			"html_url": "https://github.com/org/pub/pull/88",
		})
	}))
	defer ghSrv.Close()

	gh, _ := ghadapter.New(ghadapter.Config{APIBaseURL: ghSrv.URL})
	reg := domain.NewForgeRegistry()
	reg.Register(gh)

	inst := &domain.WorkflowInstance{
		ID: "ins_sync", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "t", Name: "sync",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_gh", InstanceID: "ins_sync", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/pub","auto_close_on_pr_merge":true}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	wiOpen := &domain.WorkItem{
		ID: "wi_open", InstanceID: "ins_sync", Title: "Open", CurrentStepID: "stp_df_github_pr_open",
		Fields: json.RawMessage(`{"github_repo":"org/pub","github_pr_number":88}`),
	}
	wiDone := &domain.WorkItem{
		ID: "wi_done", InstanceID: "ins_sync", Title: "Done", CurrentStepID: "stp_df_done",
		Fields: json.RawMessage(`{"github_repo":"org/pub","github_pr_number":89,"github_pr_merged":true}`),
	}
	_ = store.CreateWorkItem(ctx, wiOpen)
	_ = store.CreateWorkItem(ctx, wiDone)
	_ = store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: wiOpen.ID, ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#88"})
	_ = store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: wiDone.ID, ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#89"})

	svc := workflow.New(store, nil, evaluators.New()).WithForges(reg)
	rec := daemon.NewGitHubReconciler(store, svc, time.Minute)
	polled := rec.ReconcileOnce(ctx)
	if polled != 1 || calls.Load() != 1 {
		t.Fatalf("polled=%d calls=%d, want 1/1", polled, calls.Load())
	}
	updated, _ := store.GetWorkItem(ctx, wiOpen.ID)
	if updated.CurrentStepID != "stp_df_done" {
		t.Fatalf("step = %q, want stp_df_done", updated.CurrentStepID)
	}
	// Next poll must skip wiOpen since github_pr_merged is now true.
	if polled2 := rec.ReconcileOnce(ctx); polled2 != 0 {
		t.Fatalf("second ReconcileOnce polled %d, want 0", polled2)
	}
}
