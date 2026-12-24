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
	// Draft, Author, AuthorAssociation and HeadRepo are reported by forges
	// that know them (Combine's upstream PR API, GitHub).
	Draft             bool   `json:"draft,omitempty"`
	Author            string `json:"author,omitempty"`
	AuthorAssociation string `json:"author_association,omitempty"`
	HeadRepo          string `json:"head_repo,omitempty"` // repository the head branch lives in (forks)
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
	// ForceWithLease, when set to a full commit SHA, lets the publish replace
	// an upstream branch that is still at exactly that commit even if the new
	// branch does not contain it (after a rebase). An upstream branch at any
	// other commit is refused. Combine calls it force_with_lease.
	ForceWithLease string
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
	// BranchContains reports whether commit is the tip of branch or in its
	// history. A commit Combine does not have is not contained. A missing
	// repository or branch is ErrNotFound.
	BranchContains(ctx context.Context, repo, branch, commit string) (bool, error)
}

// ChangedFile is one file that a branch changes.
type ChangedFile struct {
	Path    string
	OldPath string // set for a rename
	Status  string // "added", "modified", "deleted" or "renamed"
	// AddedLines holds the text of the added lines. It is incomplete when
	// LinesMissing is set, because the forge left out lines of a large file.
	AddedLines   []string
	LinesMissing bool
}

// BranchChanges lists the files a branch changes since it left its base.
type BranchChanges struct {
	Commit string // the commit the head pointed at
	Files  []ChangedFile
	// TotalFiles counts all changed files, also those the forge left out of
	// Files because there are too many.
	TotalFiles int
}

// ChangeLister is an optional capability implemented by forges (Combine) that
// can list what head, a branch or commit, changes since it left base. A missing
// repository, base or head is ErrNotFound.
type ChangeLister interface {
	ListBranchChanges(ctx context.Context, repo, base, head string) (*BranchChanges, error)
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
	// AlreadyMerged is true when the forge found the pull request merged at the
	// requested head and treated the merge as done.
	AlreadyMerged bool `json:"already_merged,omitempty"`
	// BaseSynced is true when the forge also updated its local copy of the
	// target branch.
	BaseSynced bool `json:"base_synced,omitempty"`
	// BranchDeleted is true when the head branch was deleted after the merge.
	// A failed delete does not fail the merge; BranchDeleteWarning says why.
	BranchDeleted       bool   `json:"branch_deleted,omitempty"`
	BranchDeleteWarning string `json:"branch_delete_warning,omitempty"`
}

// PullRequestMerger is an optional capability implemented by forges (GitHub)
// that can merge a pull request server-side, so agents never need forge
// credentials to land a reviewed change.
type PullRequestMerger interface {
	MergePullRequest(ctx context.Context, in MergePullRequestInput) (*MergePullRequestResult, error)
}

// ReviewUpstreamPullRequestInput submits a review on an upstream pull request.
// OnBehalfOf names the actor for the forge's audit only; it is never written
// into the review body.
type ReviewUpstreamPullRequestInput struct {
	Repo       string
	Number     int64
	Event      string // "APPROVE", "COMMENT" or "REQUEST_CHANGES"
	Body       string
	HeadSHA    string
	OnBehalfOf string
}

// ReviewUpstreamPullRequestResult describes a submitted review.
type ReviewUpstreamPullRequestResult struct {
	ID          int64  `json:"id"`
	State       string `json:"state"`
	Body        string `json:"body"`
	HeadSHA     string `json:"head_sha"`
	SubmittedAt string `json:"submitted_at"`
	URL         string `json:"url"`
}

// MergeUpstreamPullRequestInput merges an upstream pull request pinned to
// HeadSHA. OnBehalfOf names the actor for the forge's audit only; it is never
// written into the commit title or message.
type MergeUpstreamPullRequestInput struct {
	Repo          string
	Number        int64
	HeadSHA       string
	Method        string // "merge", "squash" or "rebase"; empty = forge default
	CommitTitle   string
	CommitMessage string
	DeleteBranch  bool
	OnBehalfOf    string
}

// CloseUpstreamPullRequestInput closes an upstream pull request without
// merging, after posting Comment on it. OnBehalfOf is audit-only.
type CloseUpstreamPullRequestInput struct {
	Repo       string
	Number     int64
	Comment    string
	OnBehalfOf string
}

// UpstreamPullRequestClient is an optional capability of local-first forges
// (Combine) that read, review, merge and close pull requests on the upstream
// forge on Flow's behalf, so Flow needs no upstream credentials. Repo is the
// local repository name; the forge knows its upstream. A head mismatch on
// merge is ErrPullRequestChanged (and ErrInvalidState).
type UpstreamPullRequestClient interface {
	GetUpstreamPullRequest(ctx context.Context, repo string, number int64) (*ForgePullRequest, error)
	ListUpstreamPullRequests(ctx context.Context, repo, state string) ([]ForgePullRequest, error)
	ReviewUpstreamPullRequest(ctx context.Context, in ReviewUpstreamPullRequestInput) (*ReviewUpstreamPullRequestResult, error)
	MergeUpstreamPullRequest(ctx context.Context, in MergeUpstreamPullRequestInput) (*MergePullRequestResult, error)
	CloseUpstreamPullRequest(ctx context.Context, in CloseUpstreamPullRequestInput) (*ForgePullRequest, error)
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

// RefReader reads a repository at a tag, branch or commit (ref).
type RefReader interface {
	// ListTags returns the names of all tags, in no particular order.
	ListTags(ctx context.Context, repo string) ([]string, error)
	ReadFile(ctx context.Context, repo, ref, path string) ([]byte, error)
}

// RepoReader is an optional capability implemented by forges (GitHub) that can
// list the files of a repository.
type RepoReader interface {
	RefReader
	// ListFiles returns the names of the files directly in dir ("" is the
	// root). A missing directory is ErrNotFound.
	ListFiles(ctx context.Context, repo, ref, dir string) ([]string, error)
}

// RefComparer is an optional capability implemented by forges (Combine) that
// can compare two refs of a repository.
type RefComparer interface {
	RefReader
	// ListAddedFiles returns the paths that head has and base lacks, the new
	// paths of renamed files included. It fails rather than leave any out.
	ListAddedFiles(ctx context.Context, repo, base, head string) ([]string, error)
}

// ReleasePromoter is an optional capability implemented by forges (Combine)
// that keep which release is live. It makes exactly the saved subject live and
// returns the revision that made it so. Repeating a call that succeeded returns
// the same revision. ErrReleaseStale means another release went live since the
// subject was saved, and nothing changed.
type ReleasePromoter interface {
	PromoteRelease(ctx context.Context, subject *GateSubject) (revision int64, err error)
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

// Changes retrieves the named adapter if it implements ChangeLister.
func (r *ForgeRegistry) Changes(name string) (ChangeLister, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	c, ok := f.(ChangeLister)
	return c, ok
}

// Promoter retrieves the named adapter if it implements ReleasePromoter.
func (r *ForgeRegistry) Promoter(name string) (ReleasePromoter, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	p, ok := f.(ReleasePromoter)
	return p, ok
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

// UpstreamPRs retrieves the named adapter if it implements
// UpstreamPullRequestClient.
func (r *ForgeRegistry) UpstreamPRs(name string) (UpstreamPullRequestClient, bool) {
	f, ok := r.Get(name)
	if !ok {
		return nil, false
	}
	u, ok := f.(UpstreamPullRequestClient)
	return u, ok
}
