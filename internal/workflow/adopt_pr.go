// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AdoptPullRequestRequest adopts an upstream pull request Flow did not open,
// such as one from Dependabot or an outside contributor.
type AdoptPullRequestRequest struct {
	InstanceID string
	PRNumber   int64
	// Title, Description and Priority override the defaults derived from the
	// pull request.
	Title       string
	Description string
	Priority    domain.Priority
	// ActorAgentID is who adopts it; only audited.
	ActorAgentID string
}

// AdoptPullRequestResult describes an adoption.
type AdoptPullRequestResult struct {
	WorkItem *domain.WorkItem `json:"work_item"`
	// AlreadyAdopted is true when a work item of the instance already linked
	// the pull request; WorkItem is that item and nothing was created.
	AlreadyAdopted bool `json:"already_adopted"`
}

// AdoptPullRequest creates a work item for an open upstream pull request,
// placed directly at the template's open-PR step so the merge gate applies to
// it. No branch is published and no pull request is opened. The item has no
// approved commit: someone who may approve the publish gate must review the
// pull request and approve its head (`flow approve <id> --commit <sha>`)
// before Flow merges it. Errors:
//   - domain.ErrValidation if PRNumber is not positive
//   - domain.ErrInvalidState if the template has no open-PR step, or the pull
//     request is merged or not open
//   - domain.ErrRuntimeUnavailable if no forge can read the pull request
func (s *Service) AdoptPullRequest(ctx context.Context, req AdoptPullRequestRequest) (*AdoptPullRequestResult, error) {
	if req.PRNumber <= 0 {
		return nil, fmt.Errorf("%w: pr_number must be a positive pull request number", domain.ErrValidation)
	}
	inst, err := s.store.GetInstance(ctx, req.InstanceID)
	if err != nil {
		return nil, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, err
	}
	step, ok := openPRStep(tmpl)
	if !ok {
		return nil, fmt.Errorf("%w: template %s has no step where pull requests wait to merge, so pull requests cannot be adopted into instance %s", domain.ErrInvalidState, tmpl.ID, inst.ID)
	}
	access, err := s.upstreamPRAccess(inst, nil)
	if err != nil {
		return nil, err
	}
	ghRepo := instanceConfig(inst, "github").Repo
	pr, err := access.get(ctx, ghRepo, req.PRNumber)
	if err != nil {
		return nil, fmt.Errorf("%w: read pull request #%d via %s: %w", domain.ErrHookFailed, req.PRNumber, access.name(), err)
	}
	if ghRepo == "" {
		ghRepo = repoFromPRURL(pr.URL)
	}
	if ghRepo == "" {
		return nil, fmt.Errorf("%w: instance %s has no GitHub repository configured, and pull request #%d has no GitHub URL to take it from", domain.ErrInvalidState, inst.ID, req.PRNumber)
	}
	num := pr.Number
	if num <= 0 {
		num = req.PRNumber
	}
	extID := fmt.Sprintf("%s#%d", ghRepo, num)

	existing, err := s.linkedItems(ctx, inst.ID, "pull_request", ghRepo, num)
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return &AdoptPullRequestResult{WorkItem: existing[0], AlreadyAdopted: true}, nil
	}
	if pr.Merged {
		return nil, fmt.Errorf("%w: pull request %s is already merged", domain.ErrInvalidState, extID)
	}
	if pr.State != "open" {
		return nil, fmt.Errorf("%w: pull request %s is %s, not open", domain.ErrInvalidState, extID, cleanText(pr.State, 20))
	}

	prURL := safeURL(pr.URL, fmt.Sprintf("https://github.com/%s/pull/%d", ghRepo, num))
	fields := map[string]any{
		"external_pr":                  true,
		"github_repo":                  ghRepo,
		"github_pr_number":             num,
		"github_pr_url":                prURL,
		"github_pr_state":              pr.State,
		"github_pr_merged":             false,
		"github_pr_head_sha":           normalizeSHA(pr.HeadSHA),
		"base_branch":                  pr.TargetBranch,
		"github_pr_source_branch":      pr.SourceBranch,
		"github_pr_author":             pr.Author,
		"github_pr_author_association": pr.AuthorAssociation,
		"pr_title":                     pr.Title,
	}
	if combineRepo := firstNonEmpty(access.combineRepo, instanceConfig(inst, "combine").Repo); combineRepo != "" {
		fields["combine_repo"] = combineRepo
	}
	priority := req.Priority
	if priority == "" {
		priority = domain.PriorityNormal
	}
	// The ID follows from the pull request, so two adoptions racing each
	// other cannot both create an item.
	sum := sha256.Sum256([]byte(inst.ID + "\npull_request\n" + strings.ToLower(extID)))
	item := &domain.WorkItem{
		ID:            "wi_" + hex.EncodeToString(sum[:6]),
		InstanceID:    inst.ID,
		Title:         firstNonEmpty(req.Title, cleanText(pr.Title, 200), fmt.Sprintf("External PR #%d", num)),
		Description:   firstNonEmpty(req.Description, adoptedPRDescription(pr, extID, prURL)),
		CurrentStepID: step.ID,
		Priority:      priority,
		Fields:        mustMarshalJSON(fields),
		// ApprovedCommit stays empty: adoption never approves anything.
	}
	if err := s.store.CreateWorkItem(ctx, item); err != nil {
		if prior, gerr := s.store.GetWorkItem(ctx, item.ID); gerr == nil {
			return &AdoptPullRequestResult{WorkItem: prior, AlreadyAdopted: true}, nil
		}
		return nil, err
	}
	if err := s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
		WorkItemID: item.ID, ServiceType: "pull_request", Adapter: "github", ExternalID: extID, URL: prURL,
	}); err != nil {
		return nil, err
	}
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventForgePRAdopted,
		AgentID:    req.ActorAgentID,
		WorkflowID: inst.ID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id":       item.ID,
			"adapter":            "github",
			"via":                access.name(),
			"repo":               ghRepo,
			"pr_number":          num,
			"url":                prURL,
			"head_sha":           normalizeSHA(pr.HeadSHA),
			"author":             pr.Author,
			"author_association": pr.AuthorAssociation,
			"step_id":            step.ID,
		}),
	})
	s.emitRuleEvent(ctx, inst, itemCreatedEvent(item))
	created, err := s.store.GetWorkItem(ctx, item.ID)
	if errors.Is(err, domain.ErrNotFound) {
		return &AdoptPullRequestResult{WorkItem: item}, nil
	}
	if err != nil {
		return nil, err
	}
	return &AdoptPullRequestResult{WorkItem: created}, nil
}

// openPRStep returns the step where items wait for their pull request to
// merge, in template order.
func openPRStep(tmpl *domain.WorkflowTemplate) (domain.Step, bool) {
	for _, st := range tmpl.Steps {
		if atOpenPRStep(tmpl, st.ID) {
			return st, true
		}
	}
	return domain.Step{}, false
}

// adoptedPRDescription summarizes an adopted pull request. Its body is left
// out: it is untrusted text from outside the team.
func adoptedPRDescription(pr *domain.ForgePullRequest, extID, prURL string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Adopted external pull request %s: %s\n\n", extID, prURL)
	fmt.Fprintf(&b, "- Author: %s (%s)\n", mdCode(pr.Author, 60), mdCode(pr.AuthorAssociation, 30))
	fmt.Fprintf(&b, "- Branches: %s -> %s\n", mdCode(pr.SourceBranch, 120), mdCode(pr.TargetBranch, 120))
	fmt.Fprintf(&b, "- Head: %s\n", mdCode(normalizeSHA(pr.HeadSHA), 64))
	if pr.Draft {
		b.WriteString("- Draft: yes\n")
	}
	b.WriteString("\nThe pull request body is not copied. Review the pull request, then approve its head with `flow approve <id> --commit <sha>` before merging.")
	return b.String()
}

// repoFromPRURL returns "owner/repo" from a GitHub pull request URL such as
// https://github.com/owner/repo/pull/1, or "" if it is not one.
func repoFromPRURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return parts[0] + "/" + parts[1]
}
