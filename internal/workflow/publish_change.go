// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PublicationChange is what somebody reviewed and wants to publish. Title and
// Body leave the fort as they are: they never have internal links, logs or task
// context.
type PublicationChange struct {
	WorkItemID string
	HeadSHA    string
	HeadBranch string
	Title      string
	Body       string
	// CreateDefaultBranch lets exactly HeadSHA become the first commit of the
	// default branch of a new, empty repository.
	CreateDefaultBranch bool
}

// ChangePublisher publishes approved changes under the publication policy of
// their instance (package publication).
type ChangePublisher interface {
	Approve(ctx context.Context, actor ActionActor, c PublicationChange) (*domain.WorkItemPublication, error)
	Publish(ctx context.Context, workItemID string) (*domain.WorkItemPublication, error)
	// UpdateText changes the title and body of the open pull request.
	UpdateText(ctx context.Context, actor ActionActor, workItemID, title, body string) error
}

// WithChangePublisher sets what publishes for instances with a publication or
// merge policy. Without it they can't publish. Returns s for chaining.
func (s *Service) WithChangePublisher(p ChangePublisher) *Service {
	s.changes = p
	return s
}

// hasPublicationPolicy reports whether publishing from an instance goes through
// its publication policy. That is so as soon as it has that policy or a merge
// policy: with only the latter, publishing is off. Older instances have neither
// and keep publishing with their hooks alone.
func (s *Service) hasPublicationPolicy(ctx context.Context, instanceID string) (bool, error) {
	p, err := s.store.GetPublicationPolicy(ctx, instanceID)
	if err != nil {
		return false, err
	}
	m, err := s.store.GetMergePolicy(ctx, instanceID)
	return p.Revision > 0 || m != nil, err
}

// publishReviewed is the publish_branch and the open_pr hook of an instance
// with a publication policy: it pushes the commit that was reviewed and opens
// its pull request. Every step is safe to repeat, so the second hook, and a
// retry, only does what is left.
func (s *Service) publishReviewed(ctx context.Context, inst *domain.WorkflowInstance, cfg hookConfig, h domain.IntegrationHook, item *domain.WorkItem, ov hookOverrides) error {
	if s.changes == nil {
		return errors.New("this workflow publishes under a publication policy, but Combine's workflow actions are not configured")
	}
	if ov.caller == nil {
		return fmt.Errorf("%w: only a person or a Lead may approve a publication", domain.ErrPermissionDenied)
	}
	if err := ov.caller.Verify(ctx, inst); err != nil {
		return err
	}
	if !ov.caller.Person {
		if err := s.checkLeadPublishes(ctx, h.TransitionID, item, ov.caller.Subject); err != nil {
			return err
		}
	}
	repo, branch := handInRepo(inst, cfg, item), HandedInBranch(item)
	if repo == "" || branch == "" {
		return fmt.Errorf("publish: missing repo (%q) or branch (%q)", repo, branch)
	}
	if err := ov.peer.checkBranch(repo, branch); err != nil {
		return err
	}
	head, err := s.reviewedCommit(ctx, inst, cfg, item, repo, branch)
	if err != nil {
		return err
	}
	target := branch // of the push
	if ov.firstCommit != "" {
		if normalizeSHA(ov.firstCommit) != head {
			return fmt.Errorf("%w: first_commit is %s, but the reviewed commit is %s", domain.ErrInvalidState, cleanSHA(ov.firstCommit), head)
		}
		policy, err := s.store.GetPublicationPolicy(ctx, inst.ID)
		if err != nil {
			return err
		}
		target = policy.TargetOrEmpty().UpstreamBaseRef
	}
	if err := ov.peer.checkPublication(domain.PublicationApproval{HeadSHA: head, HeadBranch: target, CreateDefaultBranch: ov.firstCommit != ""}); err != nil {
		return err
	}

	p, _, err := s.store.GetItemPublication(ctx, item.ID)
	if errors.Is(err, domain.ErrNotFound) {
		p = &domain.WorkItemPublication{WorkItemID: item.ID}
	} else if err != nil {
		return err
	}
	if p.State == domain.PublicationStateUnknownOutcome {
		if p, err = s.changes.Publish(ctx, item.ID); err != nil { // finds out what happened
			return err
		}
	}
	if !published(p, head, target) {
		// Unlike publicPRText, nothing internal stands in for a missing text.
		title := stringField(item.Fields, fieldPRTitle)
		if title == "" {
			return fmt.Errorf("%w: set %s, the public title of the pull request, before publishing", domain.ErrInvalidState, fieldPRTitle)
		}
		change := PublicationChange{WorkItemID: item.ID, HeadSHA: head, HeadBranch: target, Title: title, Body: firstNonEmpty(stringField(item.Fields, fieldPRBody), title), CreateDefaultBranch: ov.firstCommit != ""}
		if _, err := s.changes.Approve(ctx, *ov.caller, change); err != nil {
			return fmt.Errorf("approve the publication: %w", err)
		}
		if p, err = s.changes.Publish(ctx, item.ID); err != nil {
			return fmt.Errorf("publish %s: %w", branch, err)
		}
	}
	if err := s.savePublished(ctx, inst, item, p, repo, branch); err != nil {
		return err
	}
	if !published(p, head, target) {
		return fmt.Errorf("publish %s: not finished: %s", branch, firstNonEmpty(p.Detail, "try again"))
	}
	return nil
}

// HandedInBranch is the branch in Combine that an item was handed in with.
func HandedInBranch(item *domain.WorkItem) string {
	return trimBranch(firstNonEmpty(stringField(item.Fields, "combine_branch"), stringField(item.Fields, "branch")))
}

// published reports whether head is pushed to branch and has an open pull
// request, which the first commit of a default branch never has.
func published(p *domain.WorkItemPublication, head, branch string) bool {
	if p.PublishedSHA != head || p.ApprovalOrEmpty().HeadBranch != branch {
		return false
	}
	return p.ApprovalOrEmpty().CreateDefaultBranch || p.State == domain.PublicationStatePROpen && p.PRNumber != nil
}

// updatePublished changes the text of a published pull request as actor, under
// the publication policy.
func (s *Service) updatePublished(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, req UpdatePullRequestRequest, title, body string) error {
	if s.changes == nil {
		return errors.New("this workflow publishes under a publication policy, but Combine's workflow actions are not configured")
	}
	if req.Actor == nil {
		return fmt.Errorf("%w: only a person or a Lead may change what is published", domain.ErrPermissionDenied)
	}
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	if err := req.Actor.Verify(ctx, inst); err != nil {
		return err
	}
	if !req.Actor.Person {
		i := slices.IndexFunc(tmpl.Transitions, func(tr domain.Transition) bool { return transitionHasAction(tmpl, tr.ID, "open_pr") })
		if i < 0 {
			return fmt.Errorf("%w: the template has no step that publishes", domain.ErrPermissionDenied)
		}
		if err := s.checkLeadPublishes(ctx, tmpl.Transitions[i].ID, item, req.Actor.Subject); err != nil {
			return err
		}
	}
	return s.changes.UpdateText(ctx, *req.Actor, item.ID, title, body)
}

// checkLeadPublishes requires that an agent is the Lead of the instance, or has
// the role that the template asks for at the publish step. If it asks for none,
// no other agent may publish. actorID is the agent's verified Hive ID.
func (s *Service) checkLeadPublishes(ctx context.Context, transitionID string, item *domain.WorkItem, actorID string) error {
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	if inst.Lead != "" && actorID != "" && s.NormalizeAssignee(ctx, inst.Lead) == s.NormalizeAssignee(ctx, actorID) {
		return nil
	}
	role := ""
	if tr := findTransition(tmpl, transitionID); tr != nil {
		role = tr.RequiredRoleID
		for _, st := range tmpl.Steps {
			if st.ID == tr.FromStepID && st.Type == domain.StepTypeGate {
				role = ""
				if st.Approval != nil {
					role = st.Approval.ApproverRoleID
				}
			}
		}
	}
	if role == "" || s.identity == nil || actorID == "" {
		return fmt.Errorf("%w: the publish step names no role, so only a person may publish", domain.ErrPermissionDenied)
	}
	return s.checkActorHasRole(ctx, actorID, role)
}

// reviewedCommit returns the tip of the branch, which must still be the commit
// that was handed in for review, if that is known.
func (s *Service) reviewedCommit(ctx context.Context, inst *domain.WorkflowInstance, cfg hookConfig, item *domain.WorkItem, repo, branch string) (string, error) {
	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return "", errors.New("cannot read the branch to publish because Flow has no Combine connection configured")
	}
	res, err := cmp.CompareBranch(ctx, repo, branch, handInBase(inst, cfg, item))
	if err != nil {
		return "", fmt.Errorf("read branch %q of %q in Combine: %w", branch, repo, err)
	}
	head := normalizeSHA(res.Tip)
	if !res.BranchExists || head == "" {
		return "", fmt.Errorf("%w: branch %q does not exist in Combine repository %q", domain.ErrInvalidState, branch, repo)
	}
	if flags, ok := decodeFieldsMap(item.Fields)[reviewFlagsField].(map[string]any); ok {
		if seen, _ := flags["commit"].(string); seen != "" && normalizeSHA(seen) != head {
			return "", fmt.Errorf("%w: branch %q is at %s, but %s was handed in for review. Send the item back and hand it in again", domain.ErrInvalidState, branch, head, seen)
		}
	}
	return head, nil
}

// savePublished records on the item what of p is already outside.
func (s *Service) savePublished(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, p *domain.WorkItemPublication, repo, branch string) error {
	head := p.PublishedSHA
	if head == "" {
		return nil
	}
	upstreamBranch := p.ApprovalOrEmpty().HeadBranch
	fields := decodeFieldsMap(item.Fields)
	first := fields["published_commit"] != head
	fields["combine_repo"], fields["combine_branch"] = repo, branch
	fields["upstream_branch"], fields["published_commit"] = upstreamBranch, head
	upstream := firstNonEmpty(stringField(item.Fields, "github_repo"), instanceConfig(inst, "github").Repo)
	opened := false
	if p.PRNumber != nil {
		opened = fields["github_pr_url"] != p.PRURL
		fields["github_pr_number"], fields["github_pr_url"] = *p.PRNumber, p.PRURL
		fields["github_pr_state"], fields["github_pr_merged"], fields["github_pr_head_sha"] = "open", false, head
		if upstream != "" {
			fields["github_repo"] = upstream
		}
	}
	if err := s.saveItemFields(ctx, item, fields); err != nil {
		return err
	}
	if _, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{ApprovedCommit: &head}); err != nil {
		return fmt.Errorf("record approved commit: %w", err)
	}
	item.ApprovedCommit = head
	if p.PRNumber != nil && upstream != "" && strings.EqualFold(p.Provider, "github") {
		if err := s.store.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: item.ID, ServiceType: "pull_request", Adapter: "github",
			ExternalID: fmt.Sprintf("%s#%d", upstream, *p.PRNumber), URL: p.PRURL}); err != nil {
			return fmt.Errorf("link the pull request: %w", err)
		}
	}
	if first {
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventForgeBranchPublished, WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "repo": repo, "branch": branch, "upstream_branch": upstreamBranch, "commit": head})})
	}
	if opened {
		s.recordAudit(ctx, inst, domain.AuditEvent{Type: domain.AuditEventForgePROpened, WorkflowID: item.InstanceID,
			Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "adapter": p.Provider, "repo": upstream, "pr_number": *p.PRNumber, "url": p.PRURL})})
	}
	return nil
}
