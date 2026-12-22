// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// workItemPRLink is the pull request a work item is linked to. It also
// documents the pr object of a GET /v1/items row in the OpenAPI document.
type workItemPRLink struct {
	Forge         string `json:"forge" enum:"github" doc:"Forge of the pull request"`
	Repo          string `json:"repo,omitempty" doc:"Forge repository (owner/name): fields.github_repo, else the repo of the instance's github integration"`
	Number        int64  `json:"number,omitempty" format:"int32" doc:"Pull request number (fields.github_pr_number); absent before the item is published"`
	URL           string `json:"url,omitempty" doc:"Pull request URL (fields.github_pr_url)"`
	State         string `json:"state,omitempty" doc:"Pull request state (fields.github_pr_state: open or closed)"`
	CombineRepo   string `json:"combine_repo,omitempty" doc:"Combine repository (fields.combine_repo, else the repo of the instance's combine integration)"`
	CombineBranch string `json:"combine_branch,omitempty" doc:"Combine branch of the work (fields.combine_branch)"`
}

// proto returns l as the pr object of a row, nil for no link. A number that
// does not fit the Proto field is left out.
func (l *workItemPRLink) proto() *flowv1.WorkItemPullRequest {
	if l == nil {
		return nil
	}
	pr := &flowv1.WorkItemPullRequest{
		Forge: l.Forge, Repo: l.Repo, Url: l.URL, State: l.State,
		CombineRepo: l.CombineRepo, CombineBranch: l.CombineBranch,
	}
	if l.Number <= math.MaxInt32 {
		pr.Number = int32(l.Number)
	}
	return pr
}

// integrationRepo returns the repo of inst's integration config of adapter.
func integrationRepo(inst *domain.WorkflowInstance, adapter string) string {
	if inst == nil {
		return ""
	}
	for _, ic := range inst.IntegrationConfigs {
		if !strings.EqualFold(ic.AdapterType, adapter) || len(ic.Config) == 0 {
			continue
		}
		var cfg struct {
			Repo string `json:"repo"`
		}
		if err := json.Unmarshal(ic.Config, &cfg); err == nil {
			return strings.TrimSpace(cfg.Repo)
		}
	}
	return ""
}

func fieldString(fields map[string]any, key string) string {
	s, _ := fields[key].(string)
	return strings.TrimSpace(s)
}

func fieldInt64(fields map[string]any, key string) int64 {
	switch n := fields[key].(type) {
	case float64:
		return int64(n)
	case string:
		v, _ := strconv.ParseInt(strings.TrimSpace(n), 10, 64)
		return v
	}
	return 0
}

// prLinkOf returns the pull request link of an item with the decoded fields,
// or nil when it has none (no pull request and no Combine branch). Repos left
// empty fall back to the instance's integrations (see refResolver.prLink).
func prLinkOf(fields map[string]any) *workItemPRLink {
	number := max(fieldInt64(fields, "github_pr_number"), 0)
	url := fieldString(fields, "github_pr_url")
	branch := fieldString(fields, "combine_branch")
	if number == 0 && url == "" && branch == "" {
		return nil
	}
	return &workItemPRLink{
		Forge:         "github",
		Repo:          fieldString(fields, "github_repo"),
		Number:        number,
		URL:           url,
		State:         fieldString(fields, "github_pr_state"),
		CombineRepo:   fieldString(fields, "combine_repo"),
		CombineBranch: branch,
	}
}

// instanceRepos is the github and combine integration repos of an instance.
type instanceRepos struct{ github, combine string }

// prLink returns the pull request link of an item of instance instanceID with
// the decoded fields, filling the repos from the instance's integrations.
// Instances from ListInstances come without their integrations, so they are
// read once per instance, only for items with a link.
func (r *refResolver) prLink(ctx context.Context, instanceID string, fields map[string]any) (*workItemPRLink, error) {
	link := prLinkOf(fields)
	if link == nil || (link.Repo != "" && link.CombineRepo != "") {
		return link, nil
	}
	repos, ok := r.repos[instanceID]
	if !ok {
		inst, err := r.store.GetInstance(ctx, instanceID)
		if err != nil {
			return nil, err
		}
		repos = instanceRepos{github: integrationRepo(inst, "github"), combine: integrationRepo(inst, "combine")}
		if r.repos == nil {
			r.repos = map[string]instanceRepos{}
		}
		r.repos[instanceID] = repos
	}
	if link.Repo == "" {
		link.Repo = repos.github
	}
	if link.CombineRepo == "" {
		link.CombineRepo = repos.combine
	}
	return link, nil
}

// prFilter is the pr_repo, pr_number and has_pr filters of a search.
type prFilter struct {
	repos   []string // lowercase
	numbers []int64
	hasPR   bool
}

// prFilterOf parses the PR filters of p; nil means none is set.
func prFilterOf(p itemSearchParams) (*prFilter, error) {
	f := &prFilter{hasPR: p.HasPR}
	for _, r := range splitList(p.PRRepo) {
		f.repos = append(f.repos, strings.ToLower(r))
	}
	for _, s := range splitList(p.PRNumber) {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("%w: invalid pr_number %q", domain.ErrValidation, s)
		}
		f.numbers = append(f.numbers, n)
	}
	if !f.hasPR && len(f.repos) == 0 && len(f.numbers) == 0 {
		return nil, nil
	}
	return f, nil
}

// keep reports whether an item with the pull request link passes f.
func (f *prFilter) keep(link *workItemPRLink) bool {
	if link == nil {
		return false
	}
	if len(f.repos) > 0 && !slices.Contains(f.repos, strings.ToLower(link.Repo)) &&
		!slices.Contains(f.repos, strings.ToLower(link.CombineRepo)) {
		return false
	}
	if len(f.numbers) > 0 && !slices.Contains(f.numbers, link.Number) {
		return false
	}
	return true
}

// keepPR reports whether wi passes the PR filters f.
func (r *refResolver) keepPR(ctx context.Context, f *prFilter, wi *domain.WorkItem) (bool, error) {
	link, err := r.prLink(ctx, wi.InstanceID, decodeItemFields(wi))
	if err != nil {
		return false, err
	}
	return f.keep(link), nil
}

// decodeItemFields decodes wi's fields (empty when absent or invalid).
func decodeItemFields(wi *domain.WorkItem) map[string]any {
	fields := map[string]any{}
	if len(wi.Fields) > 0 {
		_ = json.Unmarshal(wi.Fields, &fields)
	}
	return fields
}
