// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// actorHeader names the actor a call is made for. Combine only audits it.
const actorHeader = "X-WorkFort-Actor"

func upstreamPRToDomain(p *combinev1.UpstreamPullRequest) *domain.ForgePullRequest {
	return &domain.ForgePullRequest{
		Number:            p.GetNumber(),
		Title:             p.GetTitle(),
		Body:              p.GetBody(),
		SourceBranch:      p.GetSourceBranch(),
		TargetBranch:      p.GetTargetBranch(),
		State:             p.GetState(),
		Merged:            p.GetMerged(),
		HeadSHA:           p.GetHeadSha(),
		BaseSHA:           p.GetBaseSha(),
		MergeSHA:          p.GetMergeSha(),
		URL:               p.GetUrl(),
		Draft:             p.GetDraft(),
		Author:            p.GetAuthor(),
		AuthorAssociation: p.GetAuthorAssociation(),
		HeadRepo:          p.GetHeadRepo(),
	}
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
	var resp combinev1.UpstreamPullRequest
	if err := a.doUpstream(ctx, http.MethodGet, upstreamPRPath(repo, number, ""), nil, "", &resp); err != nil {
		return nil, err
	}
	return upstreamPRToDomain(&resp), nil
}

// ListUpstreamPullRequests lists the upstream pull requests in state ("open",
// "closed" or "all"; empty means open) through
// GET /api/v1/repos/{repo}/upstream/prs.
func (a *Adapter) ListUpstreamPullRequests(ctx context.Context, repo, state string) ([]domain.ForgePullRequest, error) {
	path := upstreamPRPath(repo, 0, "")
	if s := strings.TrimSpace(state); s != "" {
		path += "?" + url.Values{"state": {s}}.Encode()
	}
	var resp combinev1.ListUpstreamPullRequestsResponse
	if err := a.doUpstream(ctx, http.MethodGet, path, nil, "", &resp); err != nil {
		return nil, err
	}
	out := make([]domain.ForgePullRequest, 0, len(resp.GetPullRequests()))
	for _, p := range resp.GetPullRequests() {
		out = append(out, *upstreamPRToDomain(p))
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
	var resp combinev1.ReviewUpstreamPullRequestResponse
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/review"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	res := &domain.ReviewUpstreamPullRequestResult{
		ID: resp.GetId(), State: resp.GetState(), Body: resp.GetBody(), HeadSHA: resp.GetHeadSha(), URL: resp.GetUrl(),
	}
	if at := svcclient.Time(resp.GetSubmittedAt()); !at.IsZero() {
		res.SubmittedAt = at.Format(time.RFC3339Nano)
	}
	return res, nil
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
	var resp combinev1.MergeUpstreamPullRequestResponse
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/merge"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	return &domain.MergePullRequestResult{
		SHA: resp.GetSha(), Merged: resp.GetMerged(), Message: resp.GetMessage(), AlreadyMerged: resp.GetAlreadyMerged(),
		BaseSynced: resp.GetBaseSynced(), BranchDeleted: resp.GetBranchDeleted(), BranchDeleteWarning: resp.GetBranchDeleteWarning(),
	}, nil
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
	var resp combinev1.UpstreamPullRequest
	if err := a.doUpstream(ctx, http.MethodPost, upstreamPRPath(in.Repo, in.Number, "/close"), req, in.OnBehalfOf, &resp); err != nil {
		return nil, err
	}
	return upstreamPRToDomain(&resp), nil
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
	var e combinev1.ApiError
	_ = svcclient.Decode(respBody, &e) // not every refusal has this body
	msg := strings.TrimSpace(e.GetError())
	if msg == "" {
		msg = strings.TrimSpace(string(respBody))
	}
	where := fmt.Sprintf("combine %s %s", method, path)
	switch e.GetCode() {
	case "head_sha_mismatch":
		if e.GetHeadSha() != "" {
			msg += fmt.Sprintf(" (head is %s)", e.GetHeadSha())
		}
		return fmt.Errorf("%w: %w: %s: %s", domain.ErrPullRequestChanged, domain.ErrInvalidState, where, msg)
	case "already_merged":
		if e.GetMergeSha() != "" {
			msg += fmt.Sprintf(" (merge commit %s)", e.GetMergeSha())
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
