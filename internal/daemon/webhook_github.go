// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// GitHubWebhookConfig configures HMAC-SHA256 verification and reconciliation
// for POST /v1/webhooks/github.
type GitHubWebhookConfig struct {
	Secret     string
	SecretFile string
	Store      domain.Store
	Service    *workflow.Service
}

type githubPRWebhookPayload struct {
	Action     string `json:"action"`
	Number     int64  `json:"number"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		State   string `json:"state"`
		Merged  bool   `json:"merged"`
		HTMLURL string `json:"html_url"`
		Head    struct {
			Ref string `json:"ref"`
			SHA string `json:"sha"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"pull_request"`
}

type githubIssueWebhookPayload struct {
	Action     string `json:"action"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Issue struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		State   string `json:"state"`
		HTMLURL string `json:"html_url"`
	} `json:"issue"`
}

// HandleGitHubWebhook returns the http.Handler mounted at POST /v1/webhooks/github.
// Fails closed when no webhook secret is configured or when X-Hub-Signature-256 is
// missing or invalid.
func HandleGitHubWebhook(cfg GitHubWebhookConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if err != nil {
			http.Error(w, `{"error":"read body failed"}`, http.StatusBadRequest)
			return
		}

		secret, err := resolveWebhookSecret(cfg)
		if err != nil || secret == "" {
			http.Error(w, `{"error":"github webhook secret not configured"}`, http.StatusUnauthorized)
			return
		}

		if !verifyGitHubSignature(secret, r.Header.Get("X-Hub-Signature-256"), body) {
			http.Error(w, `{"error":"invalid webhook signature"}`, http.StatusUnauthorized)
			return
		}

		event := strings.TrimSpace(r.Header.Get("X-GitHub-Event"))
		switch event {
		case "ping":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return

		case "pull_request":
			var p githubPRWebhookPayload
			if err := json.Unmarshal(body, &p); err != nil {
				http.Error(w, `{"error":"invalid pull_request payload"}`, http.StatusBadRequest)
				return
			}
			recordGitHubWebhookAudit(r.Context(), cfg.Store, event, p.Repository.FullName, p.PullRequest.Number, p.Action, p.PullRequest.Merged)
			if cfg.Store != nil && cfg.Service != nil && p.Repository.FullName != "" && p.PullRequest.Number > 0 {
				extID := fmt.Sprintf("%s#%d", p.Repository.FullName, p.PullRequest.Number)
				wi := findLinkedOrReferencedItem(r.Context(), cfg.Store, forgeRef{
					adapter: "github", serviceType: "pull_request", repo: p.Repository.FullName, extID: extID,
					sourceBranch: p.PullRequest.Head.Ref,
				}, p.PullRequest.Title+"\n"+p.PullRequest.Body)
				if wi != nil {
					pr := &domain.ForgePullRequest{
						Number:       p.PullRequest.Number,
						Title:        p.PullRequest.Title,
						Body:         p.PullRequest.Body,
						SourceBranch: p.PullRequest.Head.Ref,
						TargetBranch: p.PullRequest.Base.Ref,
						State:        p.PullRequest.State,
						Merged:       p.PullRequest.Merged,
						HeadSHA:      p.PullRequest.Head.SHA,
						URL:          p.PullRequest.HTMLURL,
					}
					if _, _, err := cfg.Service.HandleGitHubPRState(r.Context(), wi.ID, pr, "system:github-webhook"); err != nil {
						log.Warn("github webhook pr reconcile failed", "work_item", wi.ID, "err", err)
					}
				}
			}

		case "issues":
			var p githubIssueWebhookPayload
			if err := json.Unmarshal(body, &p); err != nil {
				http.Error(w, `{"error":"invalid issues payload"}`, http.StatusBadRequest)
				return
			}
			recordGitHubWebhookAudit(r.Context(), cfg.Store, event, p.Repository.FullName, p.Issue.Number, p.Action, false)
			if cfg.Store != nil && p.Repository.FullName != "" && p.Issue.Number > 0 {
				extID := fmt.Sprintf("%s#%d", p.Repository.FullName, p.Issue.Number)
				wi := findLinkedOrReferencedItem(r.Context(), cfg.Store, forgeRef{
					adapter: "github", serviceType: "issue", repo: p.Repository.FullName, extID: extID,
				}, p.Issue.Title+"\n"+p.Issue.Body)
				if wi != nil {
					_ = cfg.Store.UpsertExternalLink(r.Context(), &domain.ExternalLink{
						WorkItemID:  wi.ID,
						ServiceType: "issue",
						Adapter:     "github",
						ExternalID:  extID,
						URL:         p.Issue.HTMLURL,
					})
					patchWebhookFields(r.Context(), cfg.Store, wi, map[string]any{
						"github_issue_number": p.Issue.Number,
						"github_issue_state":  p.Issue.State,
						"github_issue_url":    p.Issue.HTMLURL,
					}, map[string]any{"github_repo": p.Repository.FullName})
				}
			}
		}

		w.WriteHeader(http.StatusNoContent)
	})
}

func resolveWebhookSecret(cfg GitHubWebhookConfig) (string, error) {
	if sf := strings.TrimSpace(cfg.SecretFile); sf != "" {
		b, err := os.ReadFile(sf)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	return strings.TrimSpace(cfg.Secret), nil
}

func verifyGitHubSignature(secret, sigHeader string, body []byte) bool {
	const prefix = "sha256="
	sigHeader = strings.TrimSpace(sigHeader)
	if !strings.HasPrefix(sigHeader, prefix) {
		return false
	}
	got, err := hex.DecodeString(strings.TrimPrefix(sigHeader, prefix))
	if err != nil || len(got) != sha256.Size {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

func recordGitHubWebhookAudit(ctx context.Context, store domain.AuditEventStore, event, repo string, number int64, action string, merged bool) {
	if store == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"event":  event,
		"repo":   repo,
		"number": number,
		"action": action,
		"merged": merged,
	})
	_ = store.RecordAuditEvent(ctx, &domain.AuditEvent{
		Type:    domain.AuditEventGitHubWebhookReceived,
		AgentID: "system:github-webhook",
		Payload: payload,
	})
}
