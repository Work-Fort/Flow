// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Optional work item fields holding the text Flow publishes on the pull request.
const (
	fieldPRTitle = "pr_title"
	fieldPRBody  = "pr_body"
)

// publicPRTitle returns the pr_title field, or the work item title if unset.
func publicPRTitle(item *domain.WorkItem) string {
	return firstNonEmpty(stringField(item.Fields, fieldPRTitle), item.Title)
}

// publicPRText returns the title and body to publish for item. The internal
// description is never published: without a pr_body field, the body is only the
// public title and the work item ID.
func publicPRText(item *domain.WorkItem) (title, body string) {
	title = publicPRTitle(item)
	body = stringField(item.Fields, fieldPRBody)
	if body == "" {
		body = fmt.Sprintf("%s\n\nWork item: %s", title, item.ID)
	}
	return title, body
}

// UpdatePullRequestRequest holds the parameters for UpdatePullRequest.
type UpdatePullRequestRequest struct {
	WorkItemID   string
	ActorAgentID string
	// DryRun reports the change without sending it to the forge.
	DryRun bool
	// Actor is as in TransitionRequest. It is needed with a publication policy.
	Actor *ActionActor
}

// ClosePullRequestRequest holds the parameters for ClosePullRequest.
type ClosePullRequestRequest struct {
	WorkItemID   string
	ActorAgentID string
	// Comment is posted publicly on the pull request before it is closed.
	Comment string
}

// PullRequestText is the published text of a pull request.
type PullRequestText struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// PullRequestUpdate describes the outcome of UpdatePullRequest.
type PullRequestUpdate struct {
	WorkItemID string          `json:"work_item_id"`
	Repo       string          `json:"repo"`
	Number     int64           `json:"number"`
	URL        string          `json:"url,omitempty"`
	DryRun     bool            `json:"dry_run"`
	Changed    bool            `json:"changed"`
	Old        PullRequestText `json:"old"`
	New        PullRequestText `json:"new"`
}

// PullRequestClose describes the outcome of ClosePullRequest.
type PullRequestClose struct {
	WorkItemID string `json:"work_item_id"`
	Repo       string `json:"repo"`
	Number     int64  `json:"number"`
	URL        string `json:"url,omitempty"`
	State      string `json:"state"`
	Comment    string `json:"comment"`
}

// linkedPR is a work item together with the live state of its linked PR.
type linkedPR struct {
	item *domain.WorkItem
	inst *domain.WorkflowInstance
	prs  upstreamPRs
	repo string
	num  int64
	pr   *domain.ForgePullRequest
}

// UpdatePullRequest pushes the work item's public title and body to its linked
// open GitHub pull request.
func (s *Service) UpdatePullRequest(ctx context.Context, req UpdatePullRequestRequest) (*PullRequestUpdate, error) {
	l, err := s.loadLinkedOpenPR(ctx, req.WorkItemID, req.ActorAgentID)
	if err != nil {
		return nil, err
	}
	title, body := publicPRText(l.item)
	res := &PullRequestUpdate{
		WorkItemID: l.item.ID, Repo: l.repo, Number: l.num, URL: l.pr.URL, DryRun: req.DryRun,
		Old: PullRequestText{Title: l.pr.Title, Body: l.pr.Body},
		New: PullRequestText{Title: title, Body: body},
	}
	managed, err := s.hasPublicationPolicy(ctx, l.inst.ID)
	if err != nil {
		return nil, err
	}
	if managed {
		// Nothing internal stands in for a missing text.
		if res.New.Title = stringField(l.item.Fields, fieldPRTitle); res.New.Title == "" {
			return nil, fmt.Errorf("%w: set %s, the public title of the pull request", domain.ErrInvalidState, fieldPRTitle)
		}
		res.New.Body = firstNonEmpty(stringField(l.item.Fields, fieldPRBody), res.New.Title)
	}
	res.Changed = res.Old != res.New

	var callErr error
	if res.Changed && !req.DryRun {
		if managed {
			_, tmpl, _, err := s.loadCurrentContext(ctx, l.item)
			if err != nil {
				return nil, err
			}
			callErr = s.updatePublished(ctx, tmpl, l.item, req, res.New.Title, res.New.Body)
		} else if l.prs.github == nil {
			callErr = fmt.Errorf("%w: github adapter not configured", domain.ErrRuntimeUnavailable)
		} else {
			_, callErr = l.prs.github.UpdatePullRequest(ctx, domain.UpdatePullRequestInput{
				Repo: l.repo, Number: l.num, Title: &title, Body: &body,
			})
		}
	}
	s.auditPR(ctx, l, domain.AuditEventForgePRUpdated, req.ActorAgentID, callErr, map[string]any{
		"dry_run": req.DryRun,
		"changed": res.Changed,
		"old":     res.Old,
		"new":     res.New,
	})
	if callErr != nil {
		return nil, forgeCallError("update", l, callErr)
	}
	return res, nil
}

// ClosePullRequest comments on the work item's linked GitHub pull request and
// closes it without merging. The work item keeps its current step.
func (s *Service) ClosePullRequest(ctx context.Context, req ClosePullRequestRequest) (*PullRequestClose, error) {
	comment := strings.TrimSpace(req.Comment)
	if comment == "" {
		return nil, fmt.Errorf("%w: a comment is required to close a pull request", domain.ErrValidation)
	}
	l, err := s.loadLinkedOpenPR(ctx, req.WorkItemID, req.ActorAgentID)
	if err != nil {
		return nil, err
	}

	commented := false
	newState := l.pr.State
	var pr *domain.ForgePullRequest
	var callErr error
	if l.prs.viaCombine() {
		// Combine posts the comment and closes in one call.
		pr, callErr = l.prs.combine.CloseUpstreamPullRequest(ctx, domain.CloseUpstreamPullRequestInput{
			Repo: l.prs.combineRepo, Number: l.num, Comment: comment, OnBehalfOf: req.ActorAgentID,
		})
		commented = callErr == nil
	} else if callErr = l.prs.github.AddComment(ctx, l.repo, l.num, comment); callErr == nil {
		commented = true
		closed := "closed"
		pr, callErr = l.prs.github.UpdatePullRequest(ctx, domain.UpdatePullRequestInput{
			Repo: l.repo, Number: l.num, State: &closed,
		})
	}
	if callErr == nil {
		newState = pr.State
		if pr.Merged {
			callErr = fmt.Errorf("%w: pull request was merged before it could be closed", domain.ErrInvalidState)
		}
	}
	// Closing leaves the title and body alone, so the old text is the new text.
	text := PullRequestText{Title: l.pr.Title, Body: l.pr.Body}
	s.auditPR(ctx, l, domain.AuditEventForgePRClosed, req.ActorAgentID, callErr, map[string]any{
		"comment":        comment,
		"comment_posted": commented,
		"old_state":      l.pr.State,
		"new_state":      newState,
		"old":            text,
		"new":            text,
	})
	if callErr != nil {
		return nil, forgeCallError("close", l, callErr)
	}

	// Patch single keys: GitHub's webhook for this close may be updating the
	// same item. The PR is closed either way, so a failure is only logged; the
	// webhook or a sync repairs the field.
	if _, err := s.store.PatchWorkItem(ctx, l.item.ID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{
			"github_pr_state":  mustMarshalJSON(newState),
			"github_pr_merged": json.RawMessage("false"),
		},
	}); err != nil {
		log.Warn("record closed pull request", "work_item", l.item.ID, "err", err)
	}
	return &PullRequestClose{
		WorkItemID: l.item.ID, Repo: l.repo, Number: l.num, URL: l.pr.URL,
		State: newState, Comment: comment,
	}, nil
}

// loadLinkedOpenPR loads the work item, checks that the actor may publish it,
// and reads its linked GitHub PR, which must still be open. The PR is read
// through Combine's upstream PR API when the instance has a Combine repository.
func (s *Service) loadLinkedOpenPR(ctx context.Context, workItemID, actorID string) (*linkedPR, error) {
	w, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	_, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, err
	}
	if err := s.checkPublishRole(ctx, tmpl, actorID); err != nil {
		return nil, err
	}
	prs, err := s.upstreamPRAccess(inst, w)
	if err != nil {
		return nil, err
	}
	if !prs.viaCombine() {
		if managed, err := s.hasPublicationPolicy(ctx, inst.ID); err != nil {
			return nil, err
		} else if managed {
			return nil, fmt.Errorf("%w: with a publication policy, pull requests are only reached through Combine, which is not configured for this instance", domain.ErrRuntimeUnavailable)
		}
	}
	repo, num, err := s.linkedPullRequest(ctx, w.ID, "github")
	if err != nil {
		return nil, err
	}
	l := &linkedPR{item: w, inst: inst, prs: prs, repo: repo, num: num}
	if l.pr, err = prs.get(ctx, repo, num); err != nil {
		return nil, forgeCallError("read", l, err)
	}
	if l.pr.Merged {
		return nil, fmt.Errorf("%w: pull request %s#%d is already merged", domain.ErrInvalidState, repo, num)
	}
	if l.pr.State != "open" {
		return nil, fmt.Errorf("%w: pull request %s#%d is %s, not open", domain.ErrInvalidState, repo, num, l.pr.State)
	}
	return l, nil
}

// linkedPullRequest returns the PR linked to the work item on adapter. It never
// falls back to free-form item fields.
func (s *Service) linkedPullRequest(ctx context.Context, workItemID, adapter string) (string, int64, error) {
	links, err := s.store.ListExternalLinks(ctx, workItemID)
	if err != nil {
		return "", 0, err
	}
	for _, l := range links {
		if l.Adapter == adapter && l.ServiceType == "pull_request" {
			if repo, num, ok := ParseRepoRef(l.ExternalID); ok {
				return repo, num, nil
			}
		}
	}
	return "", 0, fmt.Errorf("%w: work item has no linked %s pull request", domain.ErrNotFound, adapter)
}

// checkPublishRole requires the role the template demands for publishing: that
// of the transition carrying the open_pr hook, or of the gate in front of it.
func (s *Service) checkPublishRole(ctx context.Context, tmpl *domain.WorkflowTemplate, actorID string) error {
	for _, tr := range tmpl.Transitions {
		if !transitionHasAction(tmpl, tr.ID, "open_pr") {
			continue
		}
		role := tr.RequiredRoleID
		for _, st := range tmpl.Steps {
			if st.ID == tr.FromStepID && st.Type == domain.StepTypeGate {
				// Gates are left by approval, which checks only the approver role.
				role = ""
				if st.Approval != nil {
					role = st.Approval.ApproverRoleID
				}
			}
		}
		if role == "" || s.identity == nil && !domain.IsSlotRef(role) {
			continue
		}
		if err := s.checkActorHasRole(ctx, actorID, role); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) auditPR(ctx context.Context, l *linkedPR, typ domain.AuditEventType, actorID string, callErr error, payload map[string]any) {
	payload["work_item_id"] = l.item.ID
	payload["adapter"] = "github"
	if l.prs.viaCombine() {
		payload["via"] = "combine"
	}
	payload["repo"] = l.repo
	payload["pr_number"] = l.num
	if callErr != nil {
		payload["error"] = callErr.Error()
	}
	s.recordAudit(ctx, l.inst, domain.AuditEvent{
		Type:       typ,
		AgentID:    actorID,
		WorkflowID: l.item.InstanceID,
		Payload:    mustMarshalJSON(payload),
	})
}

// forgeCallError marks err as a forge failure, so that e.g. a GitHub 404 is not
// reported as a missing work item.
func forgeCallError(verb string, l *linkedPR, err error) error {
	return fmt.Errorf("%w: %s pull request %s#%d: %w", domain.ErrHookFailed, verb, l.repo, l.num, err)
}
