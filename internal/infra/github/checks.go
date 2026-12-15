// SPDX-License-Identifier: Apache-2.0
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	checksPageSize = 100
	// checksMaxPages bounds each list. Reaching it is an error: a partial list
	// could hide a failed check.
	checksMaxPages = 50
)

type ghWorkflowRun struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	WorkflowID   int64     `json:"workflow_id"`
	Event        string    `json:"event"`
	CheckSuiteID int64     `json:"check_suite_id"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	RunStartedAt time.Time `json:"run_started_at"` // of the latest attempt
}

// runKind is what a newer run must share with an older one to replace it. The
// event counts: a workflow can run for both the push and the pull request of one
// commit, and neither result may hide the other.
type runKind struct {
	workflowID int64
	event      string
}

func (r ghWorkflowRun) kind() runKind { return runKind{r.WorkflowID, r.Event} }

// newer reports whether r started after o.
func (r ghWorkflowRun) newer(o ghWorkflowRun) bool {
	if !r.RunStartedAt.Equal(o.RunStartedAt) {
		return r.RunStartedAt.After(o.RunStartedAt)
	}
	return r.ID > o.ID
}

type ghCheckRun struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	CheckSuite struct {
		ID int64 `json:"id"`
	} `json:"check_suite"`
}

// checkState merges GitHub's status and conclusion into one word.
func checkState(status, conclusion string) string {
	if status == "completed" {
		return conclusion
	}
	return status
}

func passed(conclusion string) bool {
	return conclusion == "success" || conclusion == "skipped" || conclusion == "neutral"
}

// ListCommitChecks implements domain.CheckReader with the commit's check runs
// and its commit statuses, the older API. Workflow runs are read too, because
// check runs alone cannot tell that a newer run of the same workflow replaced
// them, that a running workflow has yet to create its next job, or that a
// workflow was cancelled or failed before creating one.
func (a *Adapter) ListCommitChecks(ctx context.Context, repo, sha string) ([]domain.CommitCheck, error) {
	rp, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	commit := rp + "/commits/" + url.PathEscape(sha)

	// Workflow runs come first: a workflow that finishes in between then counts
	// as unfinished, never the other way round.
	runs, err := listPages(ctx, a, rp+"/actions/runs?head_sha="+url.QueryEscape(sha), func(p *struct {
		Items []ghWorkflowRun `json:"workflow_runs"`
	}) []ghWorkflowRun {
		return p.Items
	})
	if err != nil {
		return nil, checksError(err, "Actions")
	}
	checkRuns, err := listPages(ctx, a, commit+"/check-runs?filter=latest", func(p *struct {
		Items []ghCheckRun `json:"check_runs"`
	}) []ghCheckRun {
		return p.Items
	})
	if err != nil {
		return nil, checksError(err, "Checks")
	}
	type status struct {
		Context string `json:"context"`
		State   string `json:"state"`
	}
	statuses, err := listPages(ctx, a, commit+"/status", func(p *struct {
		Items []status `json:"statuses"`
	}) []status {
		return p.Items
	})
	if err != nil {
		return nil, checksError(err, "Commit statuses")
	}

	latest := map[runKind]ghWorkflowRun{}
	for _, r := range runs {
		if prev, ok := latest[r.kind()]; !ok || r.newer(prev) {
			latest[r.kind()] = r
		}
	}
	replaced := map[int64]bool{} // by check suite
	for _, r := range runs {
		if r.ID != latest[r.kind()].ID {
			replaced[r.CheckSuiteID] = true
		}
	}

	var out []domain.CommitCheck
	unfinished, notPassed := map[int64]bool{}, map[int64]bool{} // by check suite
	for _, c := range checkRuns {
		if replaced[c.CheckSuite.ID] {
			continue
		}
		if c.Status != "completed" {
			unfinished[c.CheckSuite.ID] = true
		} else if !passed(c.Conclusion) {
			notPassed[c.CheckSuite.ID] = true
		}
		out = append(out, domain.CommitCheck{Name: c.Name, State: checkState(c.Status, c.Conclusion)})
	}
	for _, r := range runs {
		if replaced[r.CheckSuiteID] {
			continue
		}
		// Name the workflow itself if none of its jobs explains its state.
		explained := unfinished[r.CheckSuiteID]
		if r.Status == "completed" {
			explained = passed(r.Conclusion) || notPassed[r.CheckSuiteID]
		}
		if !explained {
			out = append(out, domain.CommitCheck{Name: r.Name, State: checkState(r.Status, r.Conclusion)})
		}
	}
	for _, s := range statuses {
		out = append(out, domain.CommitCheck{Name: s.Context, State: s.State})
	}
	return out, nil
}

// listPages reads every page of a list.
func listPages[P, T any](ctx context.Context, a *Adapter, path string, items func(*P) []T) ([]T, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var out []T
	for page := 1; page <= checksMaxPages; page++ {
		var p P
		if err := a.doJSON(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, checksPageSize, page), nil, &p); err != nil {
			return nil, err
		}
		got := items(&p)
		out = append(out, got...)
		if len(got) < checksPageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%w: github %s has more than %d entries", domain.ErrInvalidState, path, checksPageSize*checksMaxPages)
}

// checksError adds the permission that a refused read probably lacks.
func checksError(err error, permission string) error {
	if errors.Is(err, domain.ErrPermissionDenied) || errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("the GitHub token may lack read access to %q on this repository: %w", permission, err)
	}
	return err
}

var _ domain.CheckReader = (*Adapter)(nil)
