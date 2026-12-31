// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/feedlog"
)

// maxCombineWebhookBody bounds a Combine webhook body.
const maxCombineWebhookBody = 8 << 20

type combinePushPayload struct {
	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
	Sender struct {
		Username string `json:"username"`
	} `json:"sender"`
	Ref     string              `json:"ref"`
	Before  string              `json:"before"`
	After   string              `json:"after"`
	Commits []combinePushCommit `json:"commits"`
}

type combinePushCommit struct {
	ID     string `json:"id"`
	Author struct {
		Name string `json:"name"`
	} `json:"author"`
}

// author returns who pushed. Combine sends no sender for a push without an
// identity; the author of the commit pushed is used then, or "" when that is
// not known either.
func (p combinePushPayload) author() string {
	if name := strings.TrimSpace(p.Sender.Username); name != "" {
		return name
	}
	for _, c := range p.Commits {
		if c.ID == p.After {
			return strings.TrimSpace(c.Author.Name)
		}
	}
	return ""
}

type combineMergePayload struct {
	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
	PullRequest struct {
		Number       int64  `json:"number"`
		Title        string `json:"title"`
		Body         string `json:"body"`
		SourceBranch string `json:"source_branch"`
		TargetBranch string `json:"target_branch"`
		Status       string `json:"status"`
		URL          string `json:"url"`
		HTMLURL      string `json:"html_url"`
	} `json:"pull_request"`
	Sender struct {
		Username string `json:"username"`
	} `json:"sender"`
}

type combineIssuePayload struct {
	Repository struct {
		Name string `json:"name"`
	} `json:"repository"`
	Issue struct {
		Number  int64  `json:"number"`
		Title   string `json:"title"`
		Body    string `json:"body"`
		Status  string `json:"status"`
		URL     string `json:"url"`
		HTMLURL string `json:"html_url"`
	} `json:"issue"`
}

// HandleCombineWebhook returns the http.Handler mounted at
// POST /v1/webhooks/combine without WorkItemStore link persistence.
func HandleCombineWebhook(audit domain.AuditEventStore, projects domain.ProjectStore, dispatcher domain.BotDispatcher) http.Handler {
	return HandleCombineWebhookWithStore(audit, projects, dispatcher, nil)
}

// HandleCombineWebhookWithStore returns the http.Handler mounted at
// POST /v1/webhooks/combine. It accepts both X-Combine-Event and legacy
// X-SoftServe-Event headers, audits push and pull_request_merged events,
// dispatches to the project bot's vocabulary, and reconciles linked Combine
// issue/PR metadata onto WorkItems when items != nil.
func HandleCombineWebhookWithStore(audit domain.AuditEventStore, projects domain.ProjectStore, dispatcher domain.BotDispatcher, items domain.WorkItemStore) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		event := strings.TrimSpace(r.Header.Get("X-Combine-Event"))
		if event == "" {
			event = strings.TrimSpace(r.Header.Get("X-SoftServe-Event"))
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxCombineWebhookBody))
		if err != nil {
			feedlog.Unparsed(feedlog.CombineWebhook, event, err)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		standard := false
		if typ := combineStandardWebhookType(raw); typ != "" {
			standard = true
			mapped, ok := combineStandardEvents[typ]
			if !ok {
				log.Debug("combine webhook: event type ignored", "event", typ)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			event = mapped
		}
		unreadable := func(err error) {
			feedlog.Unparsed(feedlog.CombineWebhook, event, err)
			w.WriteHeader(http.StatusNoContent)
		}
		switch event {
		case "push":
			body, err := decodeCombinePush(raw, standard)
			if err != nil {
				unreadable(err)
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"repo":   body.Repository.Name,
				"ref":    body.Ref,
				"before": body.Before,
				"after":  body.After,
			})
			recordCombineEvent(r.Context(), audit, domain.AuditEventCombinePushReceived, payload)
			if dispatcher != nil && projects != nil {
				branch := strings.TrimPrefix(body.Ref, "refs/heads/")
				vocPayload := map[string]any{
					"branch":     branch,
					"commit_sha": body.After,
				}
				if author := body.author(); author != "" {
					vocPayload["author"] = author
				}
				dispatchCombineEvent(r.Context(), projects, dispatcher, body.Repository.Name, "commit_landed",
					domain.VocabularyContext{Payload: vocPayload})
			}

		case "pull_request_merged":
			body, err := decodeCombinePR(raw, standard)
			if err != nil {
				unreadable(err)
				return
			}
			payload, _ := json.Marshal(map[string]any{
				"repo":          body.Repository.Name,
				"pr_number":     body.PullRequest.Number,
				"target_branch": body.PullRequest.TargetBranch,
				"merged_by":     body.Sender.Username,
			})
			recordCombineEvent(r.Context(), audit, domain.AuditEventCombineMergeReceived, payload)
			syncCombinePRLink(r.Context(), items, body, "merged")
			if dispatcher != nil && projects != nil {
				dispatchCombineEvent(r.Context(), projects, dispatcher, body.Repository.Name, "merged",
					domain.VocabularyContext{
						Payload: map[string]any{
							"pr_number":     body.PullRequest.Number,
							"merged_by":     body.Sender.Username,
							"target_branch": body.PullRequest.TargetBranch,
						},
					})
			}

		case "pull_request_opened", "pull_request_closed":
			body, err := decodeCombinePR(raw, standard)
			if err != nil {
				unreadable(err)
				return
			}
			state := strings.TrimSpace(body.PullRequest.Status)
			if state == "" {
				if event == "pull_request_closed" {
					state = "closed"
				} else {
					state = "open"
				}
			}
			syncCombinePRLink(r.Context(), items, body, state)

		case "issue_opened", "issue_closed":
			body, err := decodeCombineIssue(raw, standard)
			if err != nil {
				unreadable(err)
				return
			}
			state := strings.TrimSpace(body.Issue.Status)
			if state == "" {
				if event == "issue_closed" {
					state = "closed"
				} else {
					state = "open"
				}
			}
			syncCombineIssueLink(r.Context(), items, body, state)

		default:
			log.Debug("combine webhook: event type ignored", "event", event)
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

func syncCombinePRLink(ctx context.Context, items domain.WorkItemStore, body combineMergePayload, state string) {
	if items == nil || body.Repository.Name == "" || body.PullRequest.Number <= 0 {
		return
	}
	extID := body.Repository.Name + "#" + strconv.FormatInt(body.PullRequest.Number, 10)
	wi := findLinkedOrReferencedItem(ctx, items, forgeRef{
		adapter: "combine", serviceType: "pull_request", repo: body.Repository.Name, extID: extID,
		sourceBranch: body.PullRequest.SourceBranch,
	}, body.PullRequest.Title+"\n"+body.PullRequest.Body)
	if wi == nil {
		return
	}
	prURL := body.PullRequest.HTMLURL
	if prURL == "" {
		prURL = body.PullRequest.URL
	}
	_ = items.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID:  wi.ID,
		ServiceType: "pull_request",
		Adapter:     "combine",
		ExternalID:  extID,
		URL:         prURL,
	})
	// An item linked to several pull requests keeps the fields of the one for
	// its own branch.
	fields := decodeJSONMap(wi.Fields)
	if have := fieldInt64(fields, "combine_pr_number"); have != 0 && have != body.PullRequest.Number &&
		branchConflicts(fields, body.PullRequest.SourceBranch) {
		return
	}
	set := map[string]any{
		"combine_pr_number": body.PullRequest.Number,
		"combine_pr_state":  state,
	}
	if prURL != "" {
		set["combine_pr_url"] = prURL
	}
	identity := map[string]any{"combine_repo": body.Repository.Name}
	if body.PullRequest.SourceBranch != "" {
		identity["combine_branch"] = body.PullRequest.SourceBranch
	}
	patchWebhookFields(ctx, items, wi, set, identity)
}

func syncCombineIssueLink(ctx context.Context, items domain.WorkItemStore, body combineIssuePayload, state string) {
	if items == nil || body.Repository.Name == "" || body.Issue.Number <= 0 {
		return
	}
	extID := body.Repository.Name + "#" + strconv.FormatInt(body.Issue.Number, 10)
	wi := findLinkedOrReferencedItem(ctx, items, forgeRef{
		adapter: "combine", serviceType: "issue", repo: body.Repository.Name, extID: extID,
	}, body.Issue.Title+"\n"+body.Issue.Body)
	if wi == nil {
		return
	}
	issueURL := body.Issue.HTMLURL
	if issueURL == "" {
		issueURL = body.Issue.URL
	}
	_ = items.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID:  wi.ID,
		ServiceType: "issue",
		Adapter:     "combine",
		ExternalID:  extID,
		URL:         issueURL,
	})
	set := map[string]any{
		"combine_issue_number": body.Issue.Number,
		"combine_issue_state":  state,
	}
	if issueURL != "" {
		set["combine_issue_url"] = issueURL
	}
	patchWebhookFields(ctx, items, wi, set, map[string]any{"combine_repo": body.Repository.Name})
}

func decodeJSONMap(raw json.RawMessage) map[string]any {
	out := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func dispatchCombineEvent(ctx context.Context, projects domain.ProjectStore, dispatcher domain.BotDispatcher, repoName, eventType string, vocCtx domain.VocabularyContext) {
	p, err := projects.GetProjectByName(ctx, repoName)
	if err != nil {
		log.Debug("combine: no project for repo", "repo", repoName, "err", err)
		return
	}
	if err := dispatcher.Dispatch(ctx, p.ID, eventType, vocCtx); err != nil {
		log.Debug("combine: dispatch skipped", "repo", repoName, "event", eventType, "err", err)
	}
}

func recordCombineEvent(ctx context.Context, audit domain.AuditEventStore, ty domain.AuditEventType, payload json.RawMessage) {
	if audit == nil {
		return
	}
	if err := audit.RecordAuditEvent(ctx, &domain.AuditEvent{Type: ty, Payload: payload}); err != nil {
		log.Warn("combine webhook: audit failed", "type", ty, "err", err)
	}
}
