// SPDX-License-Identifier: Apache-2.0

// Package combine implements domain.GitForge and domain.BranchPublisher
// against Combine's REST API using stdlib net/http, file-backed dynamic
// Bearer tokens, or TLS 1.3 mTLS client certificates.
package combine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/svcclient"
)

// Config configures an Adapter against a Combine daemon.
type Config struct {
	BaseURL    string
	Token      string
	TokenFile  string
	ClientCert string
	ClientKey  string
	CACert     string
	Timeout    time.Duration
	// Transport, when set, sends the requests instead of a transport made from the
	// certificates above.
	Transport http.RoundTripper
}

// Adapter calls Combine's REST API for issues, PRs, and upstream branch publish.
type Adapter struct {
	baseURL    string
	token      string
	tokenFile  string
	clientCert string
	httpClient *http.Client
}

// New constructs a Combine GitForge / BranchPublisher adapter.
func New(cfg Config) (*Adapter, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, errors.New("combine base URL is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	var (
		hc  *http.Client
		err error
	)
	if cfg.ClientCert != "" || cfg.ClientKey != "" {
		hc, err = flowauth.NewMTLSHTTPClient(cfg.ClientCert, cfg.ClientKey, cfg.CACert, timeout)
		if err != nil {
			return nil, fmt.Errorf("combine mTLS client: %w", err)
		}
	} else {
		hc, err = flowauth.NewHTTPClient(cfg.CACert, timeout)
		if err != nil {
			return nil, fmt.Errorf("combine HTTP client: %w", err)
		}
	}
	if cfg.Transport != nil {
		hc.Transport = cfg.Transport
	}

	return &Adapter{
		baseURL:    baseURL,
		token:      strings.TrimSpace(cfg.Token),
		tokenFile:  strings.TrimSpace(cfg.TokenFile),
		clientCert: strings.TrimSpace(cfg.ClientCert),
		httpClient: hc,
	}, nil
}

func (a *Adapter) Name() string { return "combine" }

func (a *Adapter) GetIssue(ctx context.Context, repo string, number int64) (*domain.ForgeIssue, error) {
	var resp combinev1.Issue
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d", repoPath(repo), number), nil, &resp); err != nil {
		return nil, err
	}
	return issueToDomain(&resp), nil
}

func (a *Adapter) CreateIssue(ctx context.Context, in domain.CreateIssueInput) (*domain.ForgeIssue, error) {
	req := map[string]any{"title": in.Title, "body": in.Body}
	if len(in.Labels) > 0 {
		req["labels"] = in.Labels
	}
	var resp combinev1.Issue
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/issues", req, &resp); err != nil {
		return nil, err
	}
	return issueToDomain(&resp), nil
}

func (a *Adapter) UpdateIssue(ctx context.Context, in domain.UpdateIssueInput) (*domain.ForgeIssue, error) {
	req := map[string]any{}
	if in.Title != nil {
		req["title"] = *in.Title
	}
	if in.Body != nil {
		req["body"] = *in.Body
	}
	if in.State != nil {
		req["status"] = *in.State
	}
	var resp combinev1.Issue
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(in.Repo), in.Number), req, &resp); err != nil {
		return nil, err
	}
	return issueToDomain(&resp), nil
}

func (a *Adapter) AddComment(ctx context.Context, repo string, issueNumber int64, body string) error {
	return a.doJSON(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", repoPath(repo), issueNumber), map[string]string{"body": body}, nil)
}

func (a *Adapter) GetPullRequest(ctx context.Context, repo string, number int64) (*domain.ForgePullRequest, error) {
	var resp combinev1.PullRequest
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath(repo), number), nil, &resp); err != nil {
		return nil, err
	}
	return pullRequestToDomain(&resp), nil
}

func (a *Adapter) CreatePullRequest(ctx context.Context, in domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	req := map[string]any{
		"title":         in.Title,
		"body":          in.Body,
		"source_branch": in.SourceBranch,
		"target_branch": in.TargetBranch,
	}
	var resp combinev1.PullRequest
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/pulls", req, &resp); err != nil {
		return nil, err
	}
	return pullRequestToDomain(&resp), nil
}

func (a *Adapter) UpdatePullRequest(ctx context.Context, in domain.UpdatePullRequestInput) (*domain.ForgePullRequest, error) {
	req := map[string]any{}
	if in.Title != nil {
		req["title"] = *in.Title
	}
	if in.Body != nil {
		req["body"] = *in.Body
	}
	if in.State != nil {
		req["status"] = *in.State
	}
	var resp combinev1.PullRequest
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", repoPath(in.Repo), in.Number), req, &resp); err != nil {
		return nil, err
	}
	return pullRequestToDomain(&resp), nil
}

// PublishBranch invokes Combine v0.2.0's POST /api/v1/repos/{repo}/upstream/publish
// to push a single vetted local feature branch to upstream GitHub.
func (a *Adapter) PublishBranch(ctx context.Context, in domain.PublishBranchInput) (*domain.PublishBranchResult, error) {
	req := map[string]any{
		"branch":  in.Branch,
		"dry_run": in.DryRun,
	}
	if strings.TrimSpace(in.UpstreamBranch) != "" {
		req["upstream_branch"] = strings.TrimSpace(in.UpstreamBranch)
	}
	if c := strings.TrimSpace(in.ForceWithLease); c != "" {
		req["force_with_lease"] = c
	}
	var res combinev1.PublishBranchResponse
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/upstream/publish", req, &res); err != nil {
		return nil, err
	}
	return &domain.PublishBranchResult{
		Branch: res.GetBranch(), Commit: res.GetCommit(), UpstreamBranch: res.GetUpstreamBranch(),
		UpstreamURL: res.GetUpstreamUrl(), DryRun: res.GetDryRun(),
	}, nil
}

func (a *Adapter) readToken() (string, error) {
	if a.tokenFile != "" {
		b, err := os.ReadFile(a.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read combine token file %q: %w", a.tokenFile, err)
		}
		trimmed := strings.TrimSpace(string(b))
		if strings.HasPrefix(trimmed, "{") {
			var c struct {
				Token  string `json:"token"`
				APIKey string `json:"api_key"`
			}
			if err := json.Unmarshal([]byte(trimmed), &c); err == nil {
				if strings.TrimSpace(c.Token) != "" {
					return strings.TrimSpace(c.Token), nil
				}
				if strings.TrimSpace(c.APIKey) != "" {
					return strings.TrimSpace(c.APIKey), nil
				}
			}
		}
		return trimmed, nil
	}
	return a.token, nil
}

// authorize adds the Bearer token unless the client certificate authenticates.
func (a *Adapter) authorize(req *http.Request) error {
	if a.clientCert != "" {
		return nil
	}
	tok, err := a.readToken()
	if err != nil {
		return err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	return nil
}

func (a *Adapter) doJSON(ctx context.Context, method, path string, body, out any) error {
	status, respBody, err := a.send(ctx, method, path, body, nil)
	if err != nil {
		return err
	}
	if status >= http.StatusBadRequest {
		detail := strings.TrimSpace(string(respBody))
		switch status {
		case http.StatusNotFound:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrNotFound, method, path, detail)
		case http.StatusForbidden, http.StatusUnauthorized:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrPermissionDenied, method, path, detail)
		case http.StatusConflict:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrInvalidState, method, path, detail)
		case http.StatusBadRequest:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrValidation, method, path, detail)
		case http.StatusFailedDependency:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrUpstreamPermission, method, path, detail)
		default:
			return fmt.Errorf("combine HTTP %d: %s", status, detail)
		}
	}
	return decodeBody(respBody, out)
}

// send performs one request and returns the status and body. Only transport
// failures are errors; the caller maps error statuses.
func (a *Adapter) send(ctx context.Context, method, path string, body any, header http.Header) (int, []byte, error) {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("marshal combine request: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return 0, nil, fmt.Errorf("create combine request: %w", err)
	}
	for k, vs := range header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := a.authorize(req); err != nil {
		return 0, nil, err
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", domain.ErrRuntimeUnavailable, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read combine response: %w", err)
	}
	return resp.StatusCode, respBody, nil
}

func decodeBody(respBody []byte, out any) error {
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := svcclient.Decode(respBody, out); err != nil {
			return fmt.Errorf("decode combine response: %w", err)
		}
	}
	return nil
}

func repoPath(repo string) string {
	cleaned := strings.Trim(strings.TrimSuffix(strings.TrimSpace(repo), ".git"), "/")
	if cleaned == "" {
		return "/api/v1/repos/"
	}
	parts := strings.Split(cleaned, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return "/api/v1/repos/" + strings.Join(parts, "/")
}

func issueToDomain(p *combinev1.Issue) *domain.ForgeIssue {
	return &domain.ForgeIssue{
		Number: p.GetNumber(),
		Title:  p.GetTitle(),
		Body:   p.GetBody(),
		State:  p.GetStatus(),
		Labels: p.GetLabels(),
	}
}

func pullRequestToDomain(p *combinev1.PullRequest) *domain.ForgePullRequest {
	return &domain.ForgePullRequest{
		Number:       p.GetNumber(),
		Title:        p.GetTitle(),
		Body:         p.GetBody(),
		SourceBranch: p.GetSourceBranch(),
		TargetBranch: p.GetTargetBranch(),
		State:        p.GetStatus(),
		Merged:       strings.EqualFold(p.GetStatus(), "merged"),
	}
}

var (
	_ domain.GitForge        = (*Adapter)(nil)
	_ domain.BranchPublisher = (*Adapter)(nil)
)
