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

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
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
	var resp issuePayload
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d", repoPath(repo), number), nil, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) CreateIssue(ctx context.Context, in domain.CreateIssueInput) (*domain.ForgeIssue, error) {
	req := map[string]any{"title": in.Title, "body": in.Body}
	if len(in.Labels) > 0 {
		req["labels"] = in.Labels
	}
	var resp issuePayload
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/issues", req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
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
	var resp issuePayload
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", repoPath(in.Repo), in.Number), req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) AddComment(ctx context.Context, repo string, issueNumber int64, body string) error {
	return a.doJSON(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", repoPath(repo), issueNumber), map[string]string{"body": body}, nil)
}

func (a *Adapter) GetPullRequest(ctx context.Context, repo string, number int64) (*domain.ForgePullRequest, error) {
	var resp prPayload
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", repoPath(repo), number), nil, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) CreatePullRequest(ctx context.Context, in domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	req := map[string]any{
		"title":         in.Title,
		"body":          in.Body,
		"source_branch": in.SourceBranch,
		"target_branch": in.TargetBranch,
	}
	var resp prPayload
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/pulls", req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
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
	var resp prPayload
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", repoPath(in.Repo), in.Number), req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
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
	var res domain.PublishBranchResult
	if err := a.doJSON(ctx, http.MethodPost, repoPath(in.Repo)+"/upstream/publish", req, &res); err != nil {
		return nil, err
	}
	return &res, nil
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
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal combine request: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("create combine request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := a.authorize(req); err != nil {
		return err
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrRuntimeUnavailable, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read combine response: %w", err)
	}

	if resp.StatusCode >= http.StatusBadRequest {
		switch resp.StatusCode {
		case http.StatusNotFound:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrNotFound, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusForbidden, http.StatusUnauthorized:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrPermissionDenied, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusConflict:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrInvalidState, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusBadRequest:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrValidation, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusFailedDependency:
			return fmt.Errorf("%w: combine %s %s: %s", domain.ErrUpstreamPermission, method, path, strings.TrimSpace(string(respBody)))
		default:
			return fmt.Errorf("combine HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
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

type issuePayload struct {
	Number int64    `json:"number"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Status string   `json:"status"`
	Labels []string `json:"labels"`
}

func (p issuePayload) toDomain() *domain.ForgeIssue {
	return &domain.ForgeIssue{
		Number: p.Number,
		Title:  p.Title,
		Body:   p.Body,
		State:  p.Status,
		Labels: p.Labels,
	}
}

type prPayload struct {
	Number       int64  `json:"number"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	Status       string `json:"status"`
}

func (p prPayload) toDomain() *domain.ForgePullRequest {
	return &domain.ForgePullRequest{
		Number:       p.Number,
		Title:        p.Title,
		Body:         p.Body,
		SourceBranch: p.SourceBranch,
		TargetBranch: p.TargetBranch,
		State:        p.Status,
		Merged:       strings.EqualFold(p.Status, "merged"),
	}
}

var (
	_ domain.GitForge        = (*Adapter)(nil)
	_ domain.BranchPublisher = (*Adapter)(nil)
)
