// SPDX-License-Identifier: Apache-2.0
package daemon_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	daemon "github.com/Work-Fort/Flow/internal/daemon"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

func signGitHubPayload(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestGitHubWebhook_FailClosedAuthAndPRMergeCloseout(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}

	inst := &domain.WorkflowInstance{
		ID: "ins_gh_wh", TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
		TeamID: "t", Name: "gh-wh",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_gh", InstanceID: "ins_gh_wh", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/pub","auto_close_on_pr_merge":true}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	wi := &domain.WorkItem{
		ID: "wi_gh_wh", InstanceID: "ins_gh_wh", Title: "PR Item", CurrentStepID: "stp_df_github_pr_open",
		Fields: json.RawMessage(`{"github_repo":"org/pub","github_pr_number":55}`),
	}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID: wi.ID, ServiceType: "pull_request", Adapter: "github", ExternalID: "org/pub#55",
	}); err != nil {
		t.Fatal(err)
	}

	svc := workflow.New(store, nil)

	// Empty secret -> fail closed 401.
	hNoSecret := daemon.HandleGitHubWebhook(daemon.GitHubWebhookConfig{Store: store, Service: svc})
	req0 := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader([]byte(`{}`)))
	w0 := httptest.NewRecorder()
	hNoSecret.ServeHTTP(w0, req0)
	if w0.Code != http.StatusUnauthorized {
		t.Fatalf("empty secret status = %d, want 401", w0.Code)
	}

	secretFile := filepath.Join(t.TempDir(), "wh_secret")
	if err := os.WriteFile(secretFile, []byte("sec-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := daemon.HandleGitHubWebhook(daemon.GitHubWebhookConfig{SecretFile: secretFile, Store: store, Service: svc})

	// Bad signature -> 401.
	badBody := []byte(`{"zen":"keep it awesome"}`)
	reqBad := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(badBody))
	reqBad.Header.Set("X-GitHub-Event", "ping")
	reqBad.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
	wBad := httptest.NewRecorder()
	h.ServeHTTP(wBad, reqBad)
	if wBad.Code != http.StatusUnauthorized {
		t.Fatalf("bad sig status = %d, want 401", wBad.Code)
	}

	// Valid ping -> 200.
	reqPing := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(badBody))
	reqPing.Header.Set("X-GitHub-Event", "ping")
	reqPing.Header.Set("X-Hub-Signature-256", signGitHubPayload("sec-1", badBody))
	wPing := httptest.NewRecorder()
	h.ServeHTTP(wPing, reqPing)
	if wPing.Code != http.StatusOK {
		t.Fatalf("ping status = %d, want 200", wPing.Code)
	}

	// Rotate secret on disk + unmerged close must NOT transition to done.
	if err := os.WriteFile(secretFile, []byte("sec-2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	unmergedPayload, _ := json.Marshal(map[string]any{
		"action":     "closed",
		"repository": map[string]any{"full_name": "org/pub"},
		"pull_request": map[string]any{
			"number": 55, "state": "closed", "merged": false,
			"html_url": "https://github.com/org/pub/pull/55",
		},
	})
	reqUnmerged := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(unmergedPayload))
	reqUnmerged.Header.Set("X-GitHub-Event", "pull_request")
	reqUnmerged.Header.Set("X-Hub-Signature-256", signGitHubPayload("sec-2", unmergedPayload))
	wUnmerged := httptest.NewRecorder()
	h.ServeHTTP(wUnmerged, reqUnmerged)
	if wUnmerged.Code != http.StatusNoContent {
		t.Fatalf("unmerged status = %d, want 204", wUnmerged.Code)
	}
	got1, _ := store.GetWorkItem(ctx, wi.ID)
	if got1.CurrentStepID != "stp_df_github_pr_open" {
		t.Fatalf("unmerged close moved step to %q, want stp_df_github_pr_open", got1.CurrentStepID)
	}

	// Merged close transitions to done with triggered_by="system:github-webhook".
	mergedPayload, _ := json.Marshal(map[string]any{
		"action":     "closed",
		"repository": map[string]any{"full_name": "org/pub"},
		"pull_request": map[string]any{
			"number": 55, "state": "closed", "merged": true,
			"html_url": "https://github.com/org/pub/pull/55",
		},
	})
	reqMerged := httptest.NewRequest(http.MethodPost, "/v1/webhooks/github", bytes.NewReader(mergedPayload))
	reqMerged.Header.Set("X-GitHub-Event", "pull_request")
	reqMerged.Header.Set("X-Hub-Signature-256", signGitHubPayload("sec-2", mergedPayload))
	wMerged := httptest.NewRecorder()
	h.ServeHTTP(wMerged, reqMerged)
	if wMerged.Code != http.StatusNoContent {
		t.Fatalf("merged status = %d, want 204", wMerged.Code)
	}
	got2, _ := store.GetWorkItem(ctx, wi.ID)
	if got2.CurrentStepID != "stp_df_done" {
		t.Fatalf("merged step = %q, want stp_df_done", got2.CurrentStepID)
	}
	hist, _ := store.GetTransitionHistory(ctx, wi.ID)
	if len(hist) == 0 || hist[len(hist)-1].TriggeredBy != "system:github-webhook" {
		t.Fatalf("history = %+v", hist)
	}
}
