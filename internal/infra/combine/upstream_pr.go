// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actorHeader names the actor a call is made for. Combine only audits it.
const actorHeader = "X-WorkFort-Actor"

// upstreamPRPayload is a pull request as Combine's upstream PR API reports it.
type upstreamPRPayload struct {
	Number            int64  `json:"number"`
	Title             string `json:"title"`
	Body              string `json:"body"`
	State             string `json:"state"`
	Merged            bool   `json:"merged"`
	Draft             bool   `json:"draft"`
	Author            string `json:"author"`
	AuthorAssociation string `json:"author_association"`
	SourceBranch      string `json:"source_branch"`
	TargetBranch      string `json:"target_branch"`
	HeadSHA           string `json:"head_sha"`
	BaseSHA           string `json:"base_sha"`
	MergeSHA          string `json:"merge_sha"`
	URL               string `json:"url"`
	HeadRepo          string `json:"head_repo"`
}

func (p upstreamPRPayload) toDomain() *domain.ForgePullRequest {
	return &domain.ForgePullRequest{
		Number:            p.Number,
		Title:             p.Title,
		Body:              p.Body,
		SourceBranch:      p.SourceBranch,
		TargetBranch:      p.TargetBranch,
		State:             p.State,
		Merged:            p.Merged,
		HeadSHA:           p.HeadSHA,
		BaseSHA:           p.BaseSHA,
		MergeSHA:          p.MergeSHA,
		URL:               p.URL,
		Draft:             p.Draft,
		Author:            p.Author,
		AuthorAssociation: p.AuthorAssociation,
		HeadRepo:          p.HeadRepo,
	}
}

// upstreamError is Combine's JSON error body.
type upstreamError struct {
	Code     string `json:"code"`
	Error    string `json:"error"`
	HeadSHA  string `json:"head_sha"`
	MergeSHA string `json:"merge_sha"`
}

func upstreamPRPath(repo string, number int64, suffix string) string {
	p := repoPath(repo) + "/upstream/prs"
	if number > 0 {
		p += fmt.Sprintf("/%d", number)
	}
	return p + suffix
}

// GetUpstreamPullRequest reads a pull request on the upstream forge through
// GET /api/v1/repos/{repo}/upstream/prs/{number}.
func (a *Adapter) GetUpstreamPullRequest(ctx context.Context, repo string, number int64) (*domain.ForgePullRequest, error) {
	if number <= 0 {
		return nil, fmt.Errorf("%w: pull request number is required", domain.ErrValidation)
	}
	var resp upstreamPRPayload
	if err := a.doUpstream(ctx, http.MethodGet, upstreamPRPath(repo, number, ""), nil, "", &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

// ListUpstreamPullRequests lists the upstream pull requests in state ("open",
// "closed" or "all"; empty means open) through
// GET /api/v1/repos/{repo}/upstream/prs.
func (a *Adapter) ListUpstreamPullRequests(ctx context.Context, repo, state string) ([]domain.ForgePullRequest, error) {
	path := upstreamPRPath(repo, 0, "")
	if s := strings.TrimSpace(state); s != "" {
		path += "?" + url.Values{"state": {s}}.Encode()
	}
	var resp struct {
		PullRequests []upstreamPRPayload `json:"pull_requests"`
	}
	if err := a.doUpstream(ctx, http.MethodGet, path, nil, "", &resp); err != nil {
		return nil, err
	}
	out := make([]domain.ForgePullRequest, 0, len(resp.PullRequests))
	for _, p := range resp.PullRequests {
		out = append(out, *p.toDomain())
	}
	return out, nil
}

// ReviewUpstreamPullRequest submits a review through
// POST /api/v1/repos/{repo}/upstream/prs/{number}/review.
func (a *Adapter) ReviewUpstreamPullRequest(ctx context.Context, in domain.ReviewUpstreamPullRequestInput) (*domain.ReviewUpstreamPullRequestResult, error) {
	if in.Number <= 0 {
		return nil, fmt.Errorf("%w: pull request number is required", domain.ErrValidation)
	}
	req := map[string]any{"event": in.Event, "body": in.Body, "head_sha": in.HeadSHA}
	if in.OnBehalfOf != "" {
		req["on_behalf_of"] = in.OnBehalfOf
	}
	var resp domain.ReviewUpstreamPullRequestResult
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/review"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// MergeUpstreamPullRequest merges a pull request pinned to its head through
// POST /api/v1/repos/{repo}/upstream/prs/{number}/merge. A pull request
// already merged at that head is a success with AlreadyMerged set.
func (a *Adapter) MergeUpstreamPullRequest(ctx context.Context, in domain.MergeUpstreamPullRequestInput) (*domain.MergePullRequestResult, error) {
	if in.Number <= 0 {
		return nil, fmt.Errorf("%w: pull request number is required", domain.ErrValidation)
	}
	req := map[string]any{"head_sha": in.HeadSHA, "delete_branch": in.DeleteBranch}
	if in.Method != "" {
		req["merge_method"] = in.Method
	}
	if in.CommitTitle != "" {
		req["commit_title"] = in.CommitTitle
	}
	if in.CommitMessage != "" {
		req["commit_message"] = in.CommitMessage
	}
	if in.OnBehalfOf != "" {
		req["on_behalf_of"] = in.OnBehalfOf
	}
	var resp domain.MergePullRequestResult
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/merge"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// CloseUpstreamPullRequest comments on and closes a pull request without
// merging through POST /api/v1/repos/{repo}/upstream/prs/{number}/close.
func (a *Adapter) CloseUpstreamPullRequest(ctx context.Context, in domain.CloseUpstreamPullRequestInput) (*domain.ForgePullRequest, error) {
	if in.Number <= 0 {
		return nil, fmt.Errorf("%w: pull request number is required", domain.ErrValidation)
	}
	req := map[string]any{"comment": in.Comment}
	if in.OnBehalfOf != "" {
		req["on_behalf_of"] = in.OnBehalfOf
	}
	var resp upstreamPRPayload
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/close"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

// doUpstream calls the upstream PR API, naming actor in X-WorkFort-Actor, and
// maps Combine's error codes to domain errors.
func (a *Adapter) doUpstream(ctx context.Context, method, path string, body any, actor string, out any) error {
	var header http.Header
	if actor != "" {
		header = http.Header{actorHeader: {actor}}
	}
	status, respBody, err := a.send(ctx, method, path, body, header)
	if err != nil {
		return err
	}
	if status >= http.StatusBadRequest {
		return upstreamStatusError(method, path, status, respBody)
	}
	return decodeBody(respBody, out)
}

func upstreamStatusError(method, path string, status int, respBody []byte) error {
	var e upstreamError
	_ = json.Unmarshal(respBody, &e)
	msg := strings.TrimSpace(e.Error)
	if msg == "" {
		msg = strings.TrimSpace(string(respBody))
	}
	where := fmt.Sprintf("combine %s %s", method, path)
	switch e.Code {
	case "head_sha_mismatch":
		if e.HeadSHA != "" {
			msg += fmt.Sprintf(" (head is %s)", e.HeadSHA)
		}
		return fmt.Errorf("%w: %w: %s: %s", domain.ErrPullRequestChanged, domain.ErrInvalidState, where, msg)
	case "already_merged":
		if e.MergeSHA != "" {
			msg += fmt.Sprintf(" (merge commit %s)", e.MergeSHA)
		}
		return fmt.Errorf("%w: %s: already merged: %s", domain.ErrInvalidState, where, msg)
	case "not_mergeable":
		return fmt.Errorf("%w: %s: not mergeable: %s", domain.ErrInvalidState, where, msg)
	case "merge_method_not_allowed", "invalid_request":
		return fmt.Errorf("%w: %s: %s", domain.ErrValidation, where, msg)
	case "forbidden":
		return fmt.Errorf("%w: %s: %s", domain.ErrPermissionDenied, where, msg)
	case "not_found":
		return fmt.Errorf("%w: %s: %s", domain.ErrNotFound, where, msg)
	case "forge_access_denied":
		return fmt.Errorf("%w: %s: %s", domain.ErrUpstreamPermission, where, msg)
	}
	// Unknown or missing code: fall back to the status.
	var sentinel error
	switch status {
	case http.StatusNotFound:
		sentinel = domain.ErrNotFound
	case http.StatusForbidden, http.StatusUnauthorized:
		sentinel = domain.ErrPermissionDenied
	case http.StatusConflict:
		sentinel = domain.ErrInvalidState
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		sentinel = domain.ErrValidation
	case http.StatusFailedDependency:
		sentinel = domain.ErrUpstreamPermission
	}
	if sentinel == nil {
		return fmt.Errorf("combine HTTP %d: %s: %s", status, where, msg)
	}
	return fmt.Errorf("%w: %s: %s", sentinel, where, msg)
}

var _ domain.UpstreamPullRequestClient = (*Adapter)(nil)
