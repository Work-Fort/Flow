// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"strings"
	"sync"
)

// ForgeIssue is the provider-agnostic representation of an issue on a Git forge.
type ForgeIssue struct {
	Number int64    `json:"number"`
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	State  string   `json:"state"`
	Labels []string `json:"labels,omitempty"`
	URL    string   `json:"url,omitempty"`
}

// CreateIssueInput supplies parameters to open an issue on a Git forge.
type CreateIssueInput struct {
	Repo   string
	Title  string
	Body   string
	Labels []string
}

// UpdateIssueInput updates issue metadata/state on a Git forge.
type UpdateIssueInput struct {
	Repo   string
	Number int64
	Title  *string
	Body   *string
	State  *string
}

// ForgePullRequest is the provider-agnostic representation of a pull request.
type ForgePullRequest struct {
	Number       int64  `json:"number"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	SourceBranch string `json:"source_branch"`
	TargetBranch string `json:"target_branch"`
	State        string `json:"state"`
	Merged       bool   `json:"merged"`
	HeadSHA      string `json:"head_sha,omitempty"`
	BaseSHA      string `json:"base_sha,omitempty"`  // target branch commit the forge compares with
	MergeSHA     string `json:"merge_sha,omitempty"` // set once merged, when known
	URL          string `json:"url,omitempty"`
}

// CreatePullRequestInput supplies parameters to open a pull request.
type CreatePullRequestInput struct {
	Repo         string
	Title        string
	Body         string
	SourceBranch string
	TargetBranch string
}

// UpdatePullRequestInput updates an existing pull request's state or metadata.
type UpdatePullRequestInput struct {
	Repo   string
	Number int64
	Title  *string
	Body   *string
	State  *string
}

// PublishBranchInput supplies parameters to promote a local Combine branch to upstream.
type PublishBranchInput struct {
	Repo           string
	Branch         string
	UpstreamBranch string
	DryRun         bool
}

// PublishBranchResult describes the outcome of publishing a branch upstream.
type PublishBranchResult struct {
	Branch         string `json:"branch"`
	Commit         string `json:"commit"`
	UpstreamBranch string `json:"upstream_branch"`
	UpstreamURL    string `json:"upstream_url"`
	DryRun         bool   `json:"dry_run"`
}

// GitForge is the hexagonal port for interacting with an external Git forge
// (such as Combine or GitHub). Implementations must be safe for concurrent use.
type GitForge interface {
	Name() string
	GetIssue(ctx context.Context, repo string, number int64) (*ForgeIssue, error)
	CreateIssue(ctx context.Context, in CreateIssueInput) (*ForgeIssue, error)
	UpdateIssue(ctx context.Context, in UpdateIssueInput) (*ForgeIssue, error)
	AddComment(ctx context.Context, repo string, issueNumber int64, body string) error
	GetPullRequest(ctx context.Context, repo string, number int64) (*ForgePullRequest, error)
	CreatePullRequest(ctx context.Context, in CreatePullRequestInput) (*ForgePullRequest, error)
	UpdatePullRequest(ctx context.Context, in UpdatePullRequestInput) (*ForgePullRequest, error)
}

// BranchPublisher is an optional capability implemented by local-first forges
// (Combine) that promote a vetted feature branch to an upstream remote.
type BranchPublisher interface {
	PublishBranch(ctx context.Context, in PublishBranchInput) (*PublishBranchResult, error)
}

// BranchComparison says whether a branch carries work that its base does not.
type BranchComparison struct {
	BranchExists bool
	BaseExists   bool
	// HasNewCommits is true when the branch has commits its base lacks. It is
	// only meaningful when both branches exist.
	HasNewCommits bool
	// Tip is the commit the branch points at, empty if it does not exist.
	Tip string
}

// BranchComparer is an optional capability implemented by forges (Combine)
// that can compare two branches. A missing repository is ErrNotFound; a missing
// branch is reported in the result.
type BranchComparer interface {
	CompareBranch(ctx context.Context, repo, branch, base string) (*BranchComparison, error)
	// BranchTip returns the commit branch points at. A missing repository or
	// branch is ErrNotFound.
	BranchTip(ctx context.Context, repo, branch string) (string, error)
}

// MergePullRequestInput supplies parameters to merge an open pull request.
// SHA pins the merge to the approved head commit so commits pushed after review
// cannot be merged unseen; the forge rejects a mismatch with
// ErrPullRequestChanged.
type MergePullRequestInput struct {
	Repo        string
	Number      int64
	SHA         string
	Method      string // "merge", "squash" or "rebase"; empty = forge default
	CommitTitle string
}

// MergePullRequestResult describes a successful merge.
type MergePullRequestResult struct {
	SHA     string `json:"sha"`
	Merged  bool   `json:"merged"`
	Message string `json:"message"`
}

// PullRequestMerger is an optional capability implemented by forges (GitHub)
// that can merge a pull request server-side, so agents never need forge
// credentials to land a reviewed change.
type PullRequestMerger interface {
	MergePullRequest(ctx context.Context, in MergePullRequestInput) (*MergePullRequestResult, error)
}

// ForgeCommit is one commit on a forge.
type ForgeCommit struct {
	SHA     string
	Subject string
}

// CommitLister is an optional capability implemented by forges (GitHub) that
// can list the commits head has beyond base, oldest first. It returns at most
// limit commits and the total count, and ErrInvalidState when head does not
// descend from base (for example after a force-push).
type CommitLister interface {
	ListCommitsBetween(ctx context.Context, repo, base, head string, limit int) (commits []ForgeCommit, total int, err error)
}

// CommitCheck is the latest result of one check on a commit. State is the
// forge's word for it: a conclusion such as "success" or "cancelled" once the
// check has finished, otherwise a status such as "queued" or "in_progress".
type CommitCheck struct {
	Name  string `json:"name"`
	State string `json:"state"`
}

// CheckReader is an optional capability implemented by forges (GitHub) that can
// list the checks of a commit. It returns every check, each once with its
// latest attempt, and leaves out workflow runs that a newer run of the same
// workflow for the same event replaced. A commit without checks gives an empty list.
type CheckReader interface {
	ListCommitChecks(ctx context.Context, repo, sha string) ([]CommitCheck, error)
}

// ForgeRegistry holds named GitForge adapters (e.g. "combine" and "github")
// so a single workflow instance can span multiple forges simultaneously.
type ForgeRegistry struct {
	mu     sync.RWMutex
	forges map[string]GitForge
}

// NewForgeRegistry creates an initialized ForgeRegistry.
func NewForgeRegistry() *ForgeRegistry {
	return &ForgeRegistry{forges: make(map[string]GitForge)}
}

// Register adds or replaces a GitForge adapter keyed by its lowercase Name().
func (r *ForgeRegistry) Register(f GitForge) {
	if r == nil || f == nil {
		return
	}
	name := strings.ToLower(strings.TrimSpace(f.Name()))
	if name == "" {
		return
	}
	r.mu.Lock()
	r.forges[name] = f
	r.mu.Unlock()
}

// Get retrieves the named GitForge adapter.
func (r *ForgeRegistry) Get(name string) (GitForge, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	f, ok := r.forges[strings.ToLower(strings.TrimSpace(name))]
	r.mu.RUnlock()
	return f, ok
}

// Publisher retrieves the named adapter if it implements BranchPublisher.
func (r *ForgeRegistry) Publisher(name string) (BranchPublisher, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	pub, ok := f.(BranchPublisher)
	return pub, ok
}

// Comparer retrieves the named adapter if it implements BranchComparer.
func (r *ForgeRegistry) Comparer(name string) (BranchComparer, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	c, ok := f.(BranchComparer)
	return c, ok
}

// Merger retrieves the named adapter if it implements PullRequestMerger.
func (r *ForgeRegistry) Merger(name string) (PullRequestMerger, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	m, ok := f.(PullRequestMerger)
	return m, ok
}
