// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actionReworkOpenPR is the integration hook action that marks a transition
// as sending an item whose pull request is open back to its worker. The hook
// does nothing itself; TransitionItem checks the caller and the live pull
// request, and clears what was approved, for marked transitions.
const actionReworkOpenPR = "rework_open_pr"

// actionReworkFromReview marks the transition that sends an item back from
// local review to its worker. TransitionItem requires a reason and refuses the
// item's own worker and assignee for it; no pull request is involved yet.
const actionReworkFromReview = "rework_from_review"

func reworksOpenPR(tmpl *domain.WorkflowTemplate, transitionID string) bool {
	return transitionHasAction(tmpl, transitionID, actionReworkOpenPR)
}

// reworkTransitionInto returns the open-PR rework transition that leaves a
// step for stepID, if any.
func reworkTransitionInto(tmpl *domain.WorkflowTemplate, stepID string) *domain.Transition {
	for i := range tmpl.Transitions {
		if tmpl.Transitions[i].ToStepID == stepID && reworksOpenPR(tmpl, tmpl.Transitions[i].ID) {
			return &tmpl.Transitions[i]
		}
	}
	return nil
}

func reworksFromReview(tmpl *domain.WorkflowTemplate, transitionID string) bool {
	return transitionHasAction(tmpl, transitionID, actionReworkFromReview)
}

// authorizeReviewRework decides whether req may send item back from local
// review: a reason is required, and the item's own worker and assignee are
// refused.
func (s *Service) authorizeReviewRework(inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) error {
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: sending an item back from local review requires a reason, which the worker's brief shows", domain.ErrValidation)
	}
	return s.refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "send it back from local review")
}

// reviewReworkHint names the transition that sends an item back from local
// review, for the error of a reject there.
func reviewReworkHint(tmpl *domain.WorkflowTemplate, stepID string) string {
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID == stepID && reworksFromReview(tmpl, tr.ID) {
			return fmt.Sprintf("to send it back to its worker, use `flow items transition <item> --transition %s --reason \"<what to fix>\"`", tr.ID)
		}
	}
	return ""
}

// authorizeRework decides whether req may send item back for rework while its
// pull request is open. It is held to the same rule as closing the pull
// request, by the authenticated caller. The pull request is read live and must
// be open; if GitHub cannot be read, nothing moves. It returns the head of the
// pull request branch Flow knows (empty without a pull request).
func (s *Service) authorizeRework(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) (string, error) {
	if strings.TrimSpace(req.Reason) == "" {
		return "", fmt.Errorf("%w: sending an item back for rework with its pull request open requires a reason, such as the failing check", domain.ErrValidation)
	}
	if err := s.refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "send it back for rework"); err != nil {
		return "", err
	}
	if err := s.checkPublishRole(ctx, tmpl, req.CallerIDs[0]); err != nil {
		return "", err
	}
	repo, num, ok := resolveLinkedNumber(ctx, s.store, inst, item, "github", "pull_request")
	if !ok {
		return "", nil
	}
	ref := fmt.Sprintf("%s#%d", repo, num)
	access, err := s.upstreamPRAccess(inst, item)
	if err != nil {
		return "", fmt.Errorf("%w: github adapter not configured, so Flow cannot check that pull request %s is open. The item has not moved", domain.ErrRuntimeUnavailable, ref)
	}
	pr, err := access.get(ctx, repo, num)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: could not check that pull request %s is open. The item has not moved; try again in a minute: %w", domain.ErrHookFailed, ref, err)
	case pr.Merged:
		return "", fmt.Errorf("%w: pull request %s is merged. Run `flow items sync %s` instead", domain.ErrInvalidState, ref, item.ID)
	case pr.State == "closed":
		return "", fmt.Errorf("%w: pull request %s is closed, not open, so it cannot be reworked. Close the item without publishing, or reopen the pull request on GitHub first", domain.ErrInvalidState, ref)
	case pr.State != "open":
		return "", fmt.Errorf("%w: GitHub did not report whether pull request %s is open. The item has not moved", domain.ErrInvalidState, ref)
	}
	known := firstNonEmpty(normalizeSHA(item.ApprovedCommit), normalizeSHA(stringField(item.Fields, "published_commit")), normalizeSHA(stringField(item.Fields, "github_pr_head_sha")), normalizeSHA(pr.HeadSHA))
	return known, nil
}

// resetForRework makes what was approved and checked for the old commit stop
// counting: the approved commit, the recorded head and the published commit
// go, and the rework is recorded. The pull request link stays; publishing
// again updates that pull request. It runs before the item moves, so that a
// failure never leaves the old approval standing at the step it came back to.
func (s *Service) resetForRework(ctx context.Context, item *domain.WorkItem, known, reason string) error {
	empty := ""
	updated, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{
		ApprovedCommit: &empty,
		FieldsPatch: map[string]json.RawMessage{
			"github_pr_head_sha": nil,
			"published_commit":   nil,
			"last_hook_error":    nil,
		},
	})
	if err != nil {
		return fmt.Errorf("reset the approval for rework: %w", err)
	}
	*item = *updated
	if err := s.store.SetPRRework(ctx, &domain.PRRework{WorkItemID: item.ID, Head: known, Reason: reason}); err != nil {
		return fmt.Errorf("record rework: %w", err)
	}
	return nil
}

// prRework returns the open rework of item, or nil.
func (s *Service) prRework(ctx context.Context, itemID string) (*domain.PRRework, error) {
	r, err := s.store.GetPRRework(ctx, itemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	return r, err
}

// stepApprovals lists the approvals that count at item's current step: those of
// its current visit (see countingDecisions). An approval given before the item
// was last sent back for rework with its pull request open was for another commit
// and does not count.
func (s *Service) stepApprovals(ctx context.Context, tmpl *domain.WorkflowTemplate, w *domain.WorkItem) ([]*domain.Approval, error) {
	approvals, err := s.store.ListApprovals(ctx, w.ID, w.CurrentStepID)
	if err != nil || len(approvals) == 0 {
		return approvals, err
	}
	history, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil {
		return nil, err
	}
	approvals, err = s.countingDecisions(ctx, findStep(tmpl, w.CurrentStepID), w, approvals, visitStart(history, w.CurrentStepID))
	if err != nil || len(approvals) == 0 || !hasReworkHistory(tmpl) {
		return approvals, err
	}
	var cutoff *domain.TransitionHistory
	for i := len(history) - 1; i >= 0; i-- {
		if reworksOpenPR(tmpl, history[i].TransitionID) {
			cutoff = history[i]
			break
		}
	}
	if cutoff == nil {
		return approvals, nil
	}
	kept := approvals[:0:0]
	for _, a := range approvals {
		if !a.Timestamp.Before(cutoff.Timestamp) {
			kept = append(kept, a)
		}
	}
	return kept, nil
}

func hasReworkHistory(tmpl *domain.WorkflowTemplate) bool {
	for _, h := range tmpl.IntegrationHooks {
		if h.Action == actionReworkOpenPR {
			return true
		}
	}
	return false
}

// reworkMergeTransition returns the transition that closes an item whose pull
// request was merged while the item was out for rework, or nil if it is not.
// The item closes from wherever it is meanwhile: its worker's step, local
// review, the publish gate or triage.
func (s *Service) reworkMergeTransition(ctx context.Context, tmpl *domain.WorkflowTemplate, w *domain.WorkItem, configuredKey string) (*domain.Transition, error) {
	rw, err := s.prRework(ctx, w.ID)
	if err != nil || rw == nil {
		return nil, err
	}
	for i := range tmpl.Transitions {
		if reworksOpenPR(tmpl, tmpl.Transitions[i].ID) {
			tr := findCloseTransition(tmpl, tmpl.Transitions[i].FromStepID, configuredKey)
			if tr != nil && tr.ToStepID == w.CurrentStepID {
				// Already closed: a merge must not close it a second time.
				return nil, nil
			}
			return tr, nil
		}
	}
	return nil, nil
}

// checkReworkRepublish runs before a sent-back item's branch is published
// again. The pull request must still be open. If its branch is at the head Flow
// knew when the item was sent back, that head is the lease the publish may
// replace (also after a rebase). If someone else pushed to it, the Combine
// branch must contain the new head: that is a normal push and needs no lease.
// Otherwise replacing it would overwrite commits Flow does not know. It
// returns the lease to send, empty when none is needed.
func (s *Service) checkReworkRepublish(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, repo, branch string) (string, error) {
	rw, err := s.prRework(ctx, item.ID)
	if err != nil {
		return "", fmt.Errorf("read the rework record: %w", err)
	}
	if rw == nil {
		return "", nil
	}
	known := normalizeSHA(rw.Head)
	prRepo, num, ok := resolveLinkedNumber(ctx, s.store, inst, item, "github", "pull_request")
	if !ok {
		return "", nil
	}
	ref := fmt.Sprintf("%s#%d", prRepo, num)
	access, err := s.upstreamPRAccess(inst, item)
	if err != nil {
		return "", fmt.Errorf("%w: github adapter not configured, so Flow cannot check pull request %s before publishing again", domain.ErrRuntimeUnavailable, ref)
	}
	pr, err := access.get(ctx, prRepo, num)
	switch {
	case err != nil:
		return "", fmt.Errorf("could not read pull request %s before publishing again; try again in a minute: %w", ref, err)
	case pr.Merged:
		return "", fmt.Errorf("%w: pull request %s was merged during the rework. Run `flow items sync %s`", domain.ErrInvalidState, ref, item.ID)
	case pr.State != "open":
		return "", fmt.Errorf("%w: pull request %s was %s during the rework, so the branch was not published. Reopen it on GitHub and hand in again, or close the item without publishing", domain.ErrInvalidState, ref, pr.State)
	}
	head := normalizeSHA(pr.HeadSHA)
	if head == "" || head == known {
		return known, nil
	}
	// Someone pushed to the pull request branch after the item was sent back.
	cmp, ok := s.forges.Comparer("combine")
	if !ok {
		return "", errors.New("cannot check whether the Combine branch contains the commits pushed to the pull request because Flow has no Combine connection configured. Nothing was published")
	}
	contains, err := cmp.BranchContains(ctx, repo, branch, head)
	switch {
	case err != nil:
		return "", fmt.Errorf("could not check whether branch %q of %q contains %s, the head of pull request %s. Nothing was published; try again in a minute: %w", branch, repo, head, ref, err)
	case !contains:
		return "", fmt.Errorf("%w: the branch of pull request %s is at %s on GitHub, but Flow only knows %s, and Combine branch %q does not contain %s. Someone pushed commits Flow does not know, and publishing would replace them, so nothing was published. Fetch them into the Combine branch (or ask your Lead), then hand in again", domain.ErrInvalidState, ref, head, known, branch, head)
	}
	// The Combine branch contains the new head, so a normal push brings it along.
	return "", nil
}

// republishWithoutLease runs when the forge refused a publish with a lease
// (refused is its error). The upstream branch can have moved while GitHub still
// reported the old pull request head, for example when the branch was already
// published by hand. The pull request is checked again, and the branch is then
// published once more without a lease. That is a normal push: it succeeds when
// the upstream branch is already at the Combine branch's tip or at a commit
// that branch contains, and is refused for any other commit, so it never
// replaces commits Flow does not know.
func (s *Service) republishWithoutLease(ctx context.Context, pub domain.BranchPublisher, inst *domain.WorkflowInstance, item *domain.WorkItem, in domain.PublishBranchInput, refused error) (*domain.PublishBranchResult, error) {
	if _, err := s.checkReworkRepublish(ctx, inst, item, in.Repo, in.Branch); err != nil {
		return nil, fmt.Errorf("%w (the first try was refused: %w)", err, refused)
	}
	in.ForceWithLease = ""
	res, err := pub.PublishBranch(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("%w (a normal push without replacing anything failed too: %w)", refused, err)
	}
	return res, nil
}

// finishRepublish runs when open_pr finds the item's pull request already
// linked. After a rework it points the item at the new head of that same pull
// request, which was just published, and ends the rework. Otherwise it does
// nothing, so the hook stays idempotent.
func (s *Service) finishRepublish(ctx context.Context, item *domain.WorkItem) error {
	rw, err := s.prRework(ctx, item.ID)
	if err != nil {
		return fmt.Errorf("read the rework record: %w", err)
	}
	if rw == nil {
		return nil
	}
	fields := decodeFieldsMap(item.Fields)
	fields["github_pr_state"] = "open"
	fields["github_pr_merged"] = false
	if head := normalizeSHA(item.ApprovedCommit); head != "" {
		fields["github_pr_head_sha"] = head
	}
	if err := s.saveItemFields(ctx, item, fields); err != nil {
		return fmt.Errorf("record republished pull request: %w", err)
	}
	if err := s.store.DeletePRRework(ctx, item.ID); err != nil {
		return fmt.Errorf("end the rework record: %w", err)
	}
	return nil
}

// reworkHint names the transition that sends back an item whose pull request
// failed its checks. Nothing moves by itself.
func (s *Service) reworkHint(ctx context.Context, inst *domain.WorkflowInstance, items []*domain.WorkItem) string {
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return ""
	}
	var lines []string
	for _, it := range items {
		for _, tr := range tmpl.Transitions {
			if tr.FromStepID == it.CurrentStepID && reworksOpenPR(tmpl, tr.ID) {
				lines = append(lines, fmt.Sprintf("To send %s back to its worker: `flow items transition %s --transition %s --reason \"<failing check>\"`.", it.ID, it.ID, tr.ID))
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "\n" + strings.Join(lines, "\n")
}
