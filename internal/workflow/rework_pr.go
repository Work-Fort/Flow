// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actionReworkOpenPR is the integration hook action that marks a transition
// as sending an item whose pull request is open back to its worker. The hook
// does nothing itself; TransitionItem checks the caller and the live pull
// request, and clears what was approved, for marked transitions.
const actionReworkOpenPR = "rework_open_pr"

// Item fields kept while an item is sent back with its pull request open.
const (
	// fieldPRRework is true from the send-back until the branch is published
	// again. The pull request stays linked meanwhile.
	fieldPRRework = "pr_rework"
	// fieldPRReworkHead is the head of the pull request branch that Flow knows,
	// and the only one a new publish may replace.
	fieldPRReworkHead = "pr_rework_head"
	// fieldPRReworkReason is the reason the item was last sent back.
	fieldPRReworkReason = "pr_rework_reason"
)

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

// authorizeRework decides whether req may send item back for rework while its
// pull request is open. It is held to the same rule as closing the pull
// request, by the authenticated caller. The pull request is read live and must
// be open; if GitHub cannot be read, nothing moves. It returns the head of the
// pull request branch Flow knows (empty without a pull request).
func (s *Service) authorizeRework(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) (string, error) {
	if strings.TrimSpace(req.Reason) == "" {
		return "", fmt.Errorf("%w: sending an item back for rework with its pull request open requires a reason, such as the failing check", domain.ErrValidation)
	}
	if err := refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "send it back for rework"); err != nil {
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
// go. The pull request link stays; publishing again updates that pull request.
func (s *Service) resetForRework(ctx context.Context, item *domain.WorkItem, known, reason string) error {
	empty := ""
	updated, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{
		ApprovedCommit: &empty,
		FieldsPatch: map[string]json.RawMessage{
			fieldPRRework:        json.RawMessage("true"),
			fieldPRReworkHead:    mustMarshalJSON(known),
			fieldPRReworkReason:  mustMarshalJSON(reason),
			"github_pr_head_sha": nil,
			"published_commit":   nil,
			"last_hook_error":    nil,
		},
	})
	if err != nil {
		return fmt.Errorf("record rework: %w", err)
	}
	*item = *updated
	return nil
}

// stepApprovals lists the approvals that count at item's current step. An
// approval given before the item was last sent back for rework with its pull
// request open was for another commit and does not count.
func (s *Service) stepApprovals(ctx context.Context, tmpl *domain.WorkflowTemplate, w *domain.WorkItem) ([]*domain.Approval, error) {
	approvals, err := s.store.ListApprovals(ctx, w.ID, w.CurrentStepID)
	if err != nil || len(approvals) == 0 || !hasReworkHistory(tmpl) {
		return approvals, err
	}
	history, err := s.store.GetTransitionHistory(ctx, w.ID)
	if err != nil {
		return nil, err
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
func reworkMergeTransition(tmpl *domain.WorkflowTemplate, w *domain.WorkItem, configuredKey string) *domain.Transition {
	if !boolField(w.Fields, fieldPRRework) {
		return nil
	}
	rt := reworkTransitionInto(tmpl, w.CurrentStepID)
	if rt == nil {
		return nil
	}
	return findCloseTransition(tmpl, rt.FromStepID, configuredKey)
}

// checkReworkRepublish runs before a sent-back item's branch is published
// again. The pull request must still be open and its branch must be at the
// head Flow knew when the item was sent back; otherwise replacing it would
// overwrite commits Flow does not know. It returns the head that may be
// replaced.
func (s *Service) checkReworkRepublish(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem) (string, error) {
	if !boolField(item.Fields, fieldPRRework) {
		return "", nil
	}
	known := normalizeSHA(stringField(item.Fields, fieldPRReworkHead))
	repo, num, ok := resolveLinkedNumber(ctx, s.store, inst, item, "github", "pull_request")
	if !ok {
		return "", nil
	}
	ref := fmt.Sprintf("%s#%d", repo, num)
	access, err := s.upstreamPRAccess(inst, item)
	if err != nil {
		return "", fmt.Errorf("%w: github adapter not configured, so Flow cannot check pull request %s before publishing again", domain.ErrRuntimeUnavailable, ref)
	}
	pr, err := access.get(ctx, repo, num)
	switch {
	case err != nil:
		return "", fmt.Errorf("could not read pull request %s before publishing again; try again in a minute: %w", ref, err)
	case pr.Merged:
		return "", fmt.Errorf("%w: pull request %s was merged during the rework. Run `flow items sync %s`", domain.ErrInvalidState, ref, item.ID)
	case pr.State != "open":
		return "", fmt.Errorf("%w: pull request %s was %s during the rework, so the branch was not published. Reopen it on GitHub and hand in again, or close the item without publishing", domain.ErrInvalidState, ref, pr.State)
	}
	if head := normalizeSHA(pr.HeadSHA); known != "" && head != "" && head != known && head != normalizeSHA(item.ApprovedCommit) {
		return "", fmt.Errorf("%w: the branch of pull request %s is at %s on GitHub, but Flow only knows %s. Someone pushed commits Flow does not know, and publishing would replace them, so nothing was published. Fetch them into the Combine branch (or ask your Lead), then hand in again", domain.ErrInvalidState, ref, head, known)
	}
	return known, nil
}

// finishRepublish runs when open_pr finds the item's pull request already
// linked. After a rework it points the item at the new head of that same pull
// request, which was just published, and ends the rework. Otherwise it does
// nothing, so the hook stays idempotent.
func (s *Service) finishRepublish(ctx context.Context, item *domain.WorkItem) error {
	if !boolField(item.Fields, fieldPRRework) {
		return nil
	}
	fields := decodeFieldsMap(item.Fields)
	delete(fields, fieldPRRework)
	delete(fields, fieldPRReworkHead)
	delete(fields, fieldPRReworkReason)
	fields["github_pr_state"] = "open"
	fields["github_pr_merged"] = false
	if head := normalizeSHA(item.ApprovedCommit); head != "" {
		fields["github_pr_head_sha"] = head
	}
	if err := s.saveItemFields(ctx, item, fields); err != nil {
		return fmt.Errorf("record republished pull request: %w", err)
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
