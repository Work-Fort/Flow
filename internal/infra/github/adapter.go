// SPDX-License-Identifier: Apache-2.0

// Package github implements domain.GitForge against the GitHub REST API using
// stdlib net/http and dynamic file-backed Bearer token re-reading.
package github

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

const DefaultAPIBaseURL = "https://api.github.com"

// Config configures a GitHub REST adapter.
type Config struct {
	APIBaseURL string
	Token      string
	TokenFile  string
	// OrgTokenFiles maps a repository owner (user or organization login,
	// matched case-insensitively) to a token file used for every request
	// against that owner's repositories. Files are re-read per request so
	// atomic 0600 secret-sync rotation applies without restart. Owners not
	// listed fall back to Token/TokenFile.
	OrgTokenFiles map[string]string
	CACert        string
	Timeout       time.Duration
	// Network, when set, is asked before every request for the proxy and extra
	// certificates to use. An empty result means those of the environment.
	Network func(context.Context) (domain.AgentNetwork, error)
}

// Adapter calls GitHub's REST v3 API for issues and pull requests.
type Adapter struct {
	baseURL    string
	token      string
	tokenFile  string
	orgTokens  map[string]string // lower(owner) -> token file
	httpClient *http.Client
}

// New constructs a GitHub GitForge adapter.
func New(cfg Config) (*Adapter, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.APIBaseURL), "/")
	if baseURL == "" {
		baseURL = DefaultAPIBaseURL
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	hc, err := flowauth.NewHTTPClient(strings.TrimSpace(cfg.CACert), timeout)
	if err != nil {
		return nil, fmt.Errorf("github HTTP client: %w", err)
	}
	if cfg.Network != nil {
		roots, err := flowauth.LoadCertPool(strings.TrimSpace(cfg.CACert))
		if err != nil {
			return nil, fmt.Errorf("github HTTP client: %w", err)
		}
		env := hc.Transport
		if env == nil {
			env = http.DefaultTransport
		}
		hc.Transport = &networkTransport{settings: cfg.Network, env: env, roots: roots}
	}
	orgTokens := make(map[string]string, len(cfg.OrgTokenFiles))
	for owner, file := range cfg.OrgTokenFiles {
		o := strings.ToLower(strings.TrimSpace(owner))
		f := strings.TrimSpace(file)
		if o == "" || f == "" {
			return nil, fmt.Errorf("%w: github org token file entry %q=%q must have owner and path", domain.ErrValidation, owner, file)
		}
		orgTokens[o] = f
	}
	return &Adapter{
		baseURL:    baseURL,
		token:      strings.TrimSpace(cfg.Token),
		tokenFile:  strings.TrimSpace(cfg.TokenFile),
		orgTokens:  orgTokens,
		httpClient: hc,
	}, nil
}

// ParseOrgTokenFiles parses "Owner=/path/to/token" entries (as supplied via
// repeated or comma-separated --github-org-token-file flags) into a map.
// Owners are matched case-insensitively; duplicate owners are rejected so a
// typo cannot silently route one org's requests with another org's token.
func ParseOrgTokenFiles(entries []string) (map[string]string, error) {
	out := make(map[string]string)
	seen := make(map[string]string)
	for _, raw := range entries {
		for _, entry := range strings.Split(raw, ",") {
			entry = strings.TrimSpace(entry)
			if entry == "" {
				continue
			}
			owner, path, ok := strings.Cut(entry, "=")
			owner, path = strings.TrimSpace(owner), strings.TrimSpace(path)
			if !ok || owner == "" || path == "" {
				return nil, fmt.Errorf("%w: github org token file %q must be Owner=/path", domain.ErrValidation, entry)
			}
			key := strings.ToLower(owner)
			if prev, dup := seen[key]; dup {
				return nil, fmt.Errorf("%w: github org token file owner %q given twice (%q and %q)", domain.ErrValidation, owner, prev, entry)
			}
			seen[key] = entry
			out[owner] = path
		}
	}
	return out, nil
}

func (a *Adapter) Name() string { return "github" }

func (a *Adapter) GetIssue(ctx context.Context, repo string, number int64) (*domain.ForgeIssue, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var resp ghIssue
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/issues/%d", rp, number), nil, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) CreateIssue(ctx context.Context, in domain.CreateIssueInput) (*domain.ForgeIssue, error) {
	rp, err := repoPath(in.Repo)
	if err != nil {
		return nil, err
	}
	req := map[string]any{"title": in.Title, "body": in.Body}
	if len(in.Labels) > 0 {
		req["labels"] = in.Labels
	}
	var resp ghIssue
	if err := a.doJSON(ctx, http.MethodPost, rp+"/issues", req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) UpdateIssue(ctx context.Context, in domain.UpdateIssueInput) (*domain.ForgeIssue, error) {
	rp, err := repoPath(in.Repo)
	if err != nil {
		return nil, err
	}
	req := map[string]any{}
	if in.Title != nil {
		req["title"] = *in.Title
	}
	if in.Body != nil {
		req["body"] = *in.Body
	}
	if in.State != nil {
		req["state"] = *in.State
	}
	var resp ghIssue
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/issues/%d", rp, in.Number), req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) AddComment(ctx context.Context, repo string, issueNumber int64, body string) error {
	rp, err := repoPath(repo)
	if err != nil {
		return err
	}
	return a.doJSON(ctx, http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", rp, issueNumber), map[string]string{"body": body}, nil)
}

func (a *Adapter) GetPullRequest(ctx context.Context, repo string, number int64) (*domain.ForgePullRequest, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	var resp ghPullRequest
	if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s/pulls/%d", rp, number), nil, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) CreatePullRequest(ctx context.Context, in domain.CreatePullRequestInput) (*domain.ForgePullRequest, error) {
	rp, err := repoPath(in.Repo)
	if err != nil {
		return nil, err
	}
	req := map[string]any{
		"title": in.Title,
		"body":  in.Body,
		"head":  in.SourceBranch,
		"base":  in.TargetBranch,
	}
	var resp ghPullRequest
	if err := a.doJSON(ctx, http.MethodPost, rp+"/pulls", req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

func (a *Adapter) UpdatePullRequest(ctx context.Context, in domain.UpdatePullRequestInput) (*domain.ForgePullRequest, error) {
	rp, err := repoPath(in.Repo)
	if err != nil {
		return nil, err
	}
	req := map[string]any{}
	if in.Title != nil {
		req["title"] = *in.Title
	}
	if in.Body != nil {
		req["body"] = *in.Body
	}
	if in.State != nil {
		req["state"] = *in.State
	}
	var resp ghPullRequest
	if err := a.doJSON(ctx, http.MethodPatch, fmt.Sprintf("%s/pulls/%d", rp, in.Number), req, &resp); err != nil {
		return nil, err
	}
	return resp.toDomain(), nil
}

// MergePullRequest merges a PR via PUT /repos/{owner}/{repo}/pulls/{n}/merge.
// GitHub enforces branch protection (required checks/reviews): a PR that is
// not mergeable returns 405 and a head SHA mismatch returns 409, both mapped
// to domain.ErrInvalidState; a mismatch is also domain.ErrPullRequestChanged.
func (a *Adapter) MergePullRequest(ctx context.Context, in domain.MergePullRequestInput) (*domain.MergePullRequestResult, error) {
	rp, err := repoPath(in.Repo)
	if err != nil {
		return nil, err
	}
	if in.Number <= 0 {
		return nil, fmt.Errorf("%w: pull request number is required", domain.ErrValidation)
	}
	req := map[string]any{}
	if s := strings.TrimSpace(in.SHA); s != "" {
		req["sha"] = s
	}
	switch m := strings.TrimSpace(in.Method); m {
	case "":
	case "merge", "squash", "rebase":
		req["merge_method"] = m
	default:
		return nil, fmt.Errorf("%w: merge method %q must be merge, squash or rebase", domain.ErrValidation, m)
	}
	if t := strings.TrimSpace(in.CommitTitle); t != "" {
		req["commit_title"] = t
	}
	var resp domain.MergePullRequestResult
	if err := a.doJSON(ctx, http.MethodPut, fmt.Sprintf("%s/pulls/%d/merge", rp, in.Number), req, &resp); err != nil {
		if errors.Is(err, domain.ErrInvalidState) && strings.Contains(err.Error(), "Head branch was modified") {
			return nil, fmt.Errorf("%w: %w", domain.ErrPullRequestChanged, err)
		}
		return nil, err
	}
	return &resp, nil
}

// ListCommitsBetween implements domain.CommitLister via
// GET /repos/{owner}/{repo}/compare/{base}...{head}.
func (a *Adapter) ListCommitsBetween(ctx context.Context, repo, base, head string, limit int) ([]domain.ForgeCommit, int, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, 0, err
	}
	var resp struct {
		Status       string `json:"status"`
		TotalCommits int    `json:"total_commits"`
		Commits      []struct {
			SHA    string `json:"sha"`
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		} `json:"commits"`
	}
	path := fmt.Sprintf("%s/compare/%s...%s?per_page=%d", rp, url.PathEscape(base), url.PathEscape(head), limit)
	if err := a.doJSON(ctx, http.MethodGet, path, nil, &resp); err != nil {
		return nil, 0, err
	}
	if resp.Status != "ahead" {
		return nil, 0, fmt.Errorf("%w: %s does not descend from %s (%s)", domain.ErrInvalidState, head, base, resp.Status)
	}
	commits := make([]domain.ForgeCommit, 0, limit)
	for _, c := range resp.Commits[:min(len(resp.Commits), limit)] {
		subject, _, _ := strings.Cut(c.Commit.Message, "\n")
		commits = append(commits, domain.ForgeCommit{SHA: c.SHA, Subject: subject})
	}
	return commits, resp.TotalCommits, nil
}

// readToken returns the Bearer token for owner. A configured per-owner token
// file takes precedence and fails closed when unreadable (never silently
// falling back to another org's credential); otherwise the default token.
func (a *Adapter) readToken(owner string) (string, error) {
	if f, ok := a.orgTokens[strings.ToLower(strings.TrimSpace(owner))]; ok && owner != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			return "", fmt.Errorf("read github token file for owner %q: %w", owner, err)
		}
		tok := strings.TrimSpace(string(b))
		if tok == "" {
			return "", fmt.Errorf("github token file for owner %q is empty", owner)
		}
		return tok, nil
	}
	if a.tokenFile != "" {
		b, err := os.ReadFile(a.tokenFile)
		if err != nil {
			return "", fmt.Errorf("read github token file %q: %w", a.tokenFile, err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return a.token, nil
}

// ownerFromPath extracts the repository owner from a "/repos/{owner}/..." API
// path built by repoPath. Returns "" for non-repository paths.
func ownerFromPath(path string) string {
	rest, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return ""
	}
	seg, _, _ := strings.Cut(rest, "/")
	owner, err := url.PathUnescape(seg)
	if err != nil {
		return ""
	}
	return owner
}

func (a *Adapter) doJSON(ctx context.Context, method, path string, body, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("marshal github request: %w", err)
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return fmt.Errorf("create github request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "WorkFort-Flow")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	tok, err := a.readToken(ownerFromPath(path))
	if err != nil {
		return err
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", domain.ErrRuntimeUnavailable, err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("read github response: %w", err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		switch resp.StatusCode {
		case http.StatusNotFound:
			return fmt.Errorf("%w: github %s %s: %s", domain.ErrNotFound, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusForbidden, http.StatusUnauthorized:
			return fmt.Errorf("%w: github %s %s: %s", domain.ErrPermissionDenied, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusUnprocessableEntity:
			return fmt.Errorf("%w: github %s %s: %s", domain.ErrValidation, method, path, strings.TrimSpace(string(respBody)))
		case http.StatusMethodNotAllowed, http.StatusConflict:
			return fmt.Errorf("%w: github %s %s: %s", domain.ErrInvalidState, method, path, strings.TrimSpace(string(respBody)))
		default:
			return fmt.Errorf("github HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		}
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode github response: %w", err)
		}
	}
	return nil
}

func repoPath(repo string) (string, error) {
	cleaned := strings.Trim(strings.TrimSuffix(strings.TrimSpace(repo), ".git"), "/")
	parts := strings.Split(cleaned, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", fmt.Errorf("%w: github repository %q must be owner/name", domain.ErrValidation, repo)
	}
	return "/repos/" + url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), nil
}

type ghIssue struct {
	Number  int64  `json:"number"`
	Title   string `json:"title"`
	Body    string `json:"body"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
	Labels  []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (i ghIssue) toDomain() *domain.ForgeIssue {
	labels := make([]string, 0, len(i.Labels))
	for _, l := range i.Labels {
		labels = append(labels, l.Name)
	}
	return &domain.ForgeIssue{
		Number: i.Number,
		Title:  i.Title,
		Body:   i.Body,
		State:  i.State,
		Labels: labels,
		URL:    i.HTMLURL,
	}
}

type ghPullRequest struct {
	Number   int64   `json:"number"`
	Title    string  `json:"title"`
	Body     string  `json:"body"`
	State    string  `json:"state"`
	Merged   bool    `json:"merged"`
	MergedAt *string `json:"merged_at"`
	HTMLURL  string  `json:"html_url"`
	Draft    bool    `json:"draft"`
	User     struct {
		Login string `json:"login"`
	} `json:"user"`
	AuthorAssociation string `json:"author_association"`
	Head              struct {
		Ref  string `json:"ref"`
		SHA  string `json:"sha"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"base"`
}

func (p ghPullRequest) toDomain() *domain.ForgePullRequest {
	headRepo := ""
	if p.Head.Repo != nil {
		headRepo = p.Head.Repo.FullName
	}
	return &domain.ForgePullRequest{
		Number:       p.Number,
		Title:        p.Title,
		Body:         p.Body,
		SourceBranch: p.Head.Ref,
		TargetBranch: p.Base.Ref,
		State:        p.State,
		Merged:       p.Merged || p.MergedAt != nil,
		HeadSHA:      p.Head.SHA,
		BaseSHA:      p.Base.SHA,
		URL:          p.HTMLURL,
		Draft:        p.Draft,
		Author:       p.User.Login,
		HeadRepo:     headRepo,
		// GitHub's author_association, e.g. "MEMBER" or "NONE".
		AuthorAssociation: p.AuthorAssociation,
	}
}

var _ domain.GitForge = (*Adapter)(nil)
