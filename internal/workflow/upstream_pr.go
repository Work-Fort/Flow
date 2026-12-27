// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// upstreamPRs is how Flow reads, merges and closes an item's upstream (GitHub)
// pull request: through Combine's upstream PR API when the instance has a
// Combine repository and Combine offers that API, so Flow needs no GitHub
// credentials; otherwise through the github adapter. Repo arguments are always
// the GitHub repository the item links; Combine is addressed by its own repo.
type upstreamPRs struct {
	combine     domain.UpstreamPullRequestClient // nil: use github
	combineRepo string
	github      domain.GitForge // may be nil when combine is set
}

// upstreamPRAccess resolves upstreamPRs for item (nil for none yet) in inst. It
// is ErrRuntimeUnavailable when neither Combine nor GitHub can be used.
func (s *Service) upstreamPRAccess(inst *domain.WorkflowInstance, item *domain.WorkItem) (upstreamPRs, error) {
	var a upstreamPRs
	if s.forges == nil {
		return a, fmt.Errorf("%w: github adapter not configured", domain.ErrRuntimeUnavailable)
	}
	if gh, ok := s.forges.Get("github"); ok {
		a.github = gh
	}
	var itemRepo string
	if item != nil {
		itemRepo = stringField(item.Fields, "combine_repo")
	}
	if repo := firstNonEmpty(itemRepo, instanceConfig(inst, "combine").Repo); repo != "" {
		if c, ok := s.forges.UpstreamPRs("combine"); ok {
			a.combine, a.combineRepo = c, repo
		}
	}
	if a.combine == nil && a.github == nil {
		return a, fmt.Errorf("%w: github adapter not configured", domain.ErrRuntimeUnavailable)
	}
	return a, nil
}

// viaCombine reports whether calls go through Combine.
func (a upstreamPRs) viaCombine() bool { return a.combine != nil }

// name is the adapter the calls go through.
func (a upstreamPRs) name() string {
	if a.viaCombine() {
		return "combine"
	}
	return "github"
}

// get reads pull request num of the GitHub repository repo.
func (a upstreamPRs) get(ctx context.Context, repo string, num int64) (*domain.ForgePullRequest, error) {
	if a.viaCombine() {
		return a.combine.GetUpstreamPullRequest(ctx, a.combineRepo, num)
	}
	return a.github.GetPullRequest(ctx, repo, num)
}

// checkReader returns what reads the checks of commits of the GitHub
// repository; nil if nothing can. With a Combine repository they are read
// through Combine's CI API, falling back to GitHub's if Combine cannot answer.
func (s *Service) checkReader(a upstreamPRs) domain.CheckReader {
	var gh domain.CheckReader
	if a.github != nil {
		gh, _ = a.github.(domain.CheckReader)
	}
	if a.combineRepo != "" {
		if ci, ok := s.forges.CILogs("combine"); ok {
			return combineChecks{ci: ci, repo: a.combineRepo, fallback: gh}
		}
	}
	return gh
}

// combineChecks reads commit checks through Combine's CI API.
type combineChecks struct {
	ci       domain.CILogReader
	repo     string // Combine repository
	fallback domain.CheckReader
}

func (c combineChecks) ListCommitChecks(ctx context.Context, repo, sha string) ([]domain.CommitCheck, error) {
	checks, err := c.ci.ListCIChecks(ctx, c.repo, sha)
	if err != nil {
		if c.fallback != nil {
			log.Warn("combine could not read checks; reading them from github", "repo", c.repo, "sha", sha, "err", err)
			checks, ghErr := c.fallback.ListCommitChecks(ctx, repo, sha)
			if ghErr != nil {
				return nil, &checksUnreadableError{combine: err, github: ghErr}
			}
			return checks, nil
		}
		return nil, err
	}
	out := make([]domain.CommitCheck, 0, len(checks))
	for _, ch := range checks {
		out = append(out, domain.CommitCheck{Name: ch.Name, State: ch.State})
	}
	return out, nil
}

// checksUnreadableError means that neither Combine nor GitHub could list the
// checks. It unwraps to GitHub's error, the last one.
type checksUnreadableError struct{ combine, github error }

func (e *checksUnreadableError) Error() string {
	return fmt.Sprintf("%v (Combine: %v)", e.github, e.combine)
}

func (e *checksUnreadableError) Unwrap() error { return e.github }
