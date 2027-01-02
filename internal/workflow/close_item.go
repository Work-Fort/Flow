// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// actionCloseWithoutPublishing is the integration hook action that marks a
// transition as closing an item that has nothing left to publish. The hook does
// nothing itself. A marked transition is only ever taken by its ID: approving
// or rejecting a gate and closing on a pull request merge never choose it.
const actionCloseWithoutPublishing = "close_without_publishing"

func closesWithoutPublishing(tmpl *domain.WorkflowTemplate, transitionID string) bool {
	return transitionHasAction(tmpl, transitionID, actionCloseWithoutPublishing)
}

// authorizeClose decides whether req may take a close_without_publishing
// transition out of item's current step. Permission goes by the authenticated
// caller, never by the actor the client names.
func (s *Service) authorizeClose(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, req TransitionRequest) error {
	if strings.TrimSpace(req.Reason) == "" {
		return fmt.Errorf("%w: closing an item without publishing requires a reason", domain.ErrValidation)
	}
	if err := s.refuseItemWorker(inst, item, req.CallerIDs, req.ActorAgentID, "close it without publishing"); err != nil {
		return err
	}
	tr := findTransition(tmpl, req.TransitionID)
	ends := tr != nil && isTerminalStep(tmpl, tr.ToStepID)
	caller := req.CallerIDs[0]
	for _, st := range tmpl.Steps {
		// Leaving a gate needs its approver role, also if the gate does not
		// publish. For a publish gate this is the role of checkPublishRole. A
		// gate may let others end the item, but never move it on to a step
		// that work goes on from.
		if st.ID == item.CurrentStepID && st.Type == domain.StepTypeGate &&
			st.Approval != nil && st.Approval.ApproverRoleID != "" && (s.identity != nil || domain.IsSlotRef(st.Approval.ApproverRoleID)) &&
			(!st.Approval.AllowNonApproverClose || !ends) {
			if err := s.checkActorHasRole(ctx, caller, st.Approval.ApproverRoleID); err != nil {
				return err
			}
		}
		// Moving on to a step that work goes on from takes who the gate names.
		if st.ID == item.CurrentStepID && !ends {
			if err := s.checkGateIdentity(ctx, &st, req.AuthMethod, req.Caller, caller); err != nil {
				return err
			}
		}
	}
	// During a rework the pull request is still open wherever the item is, so
	// every close is held to the same rule as closing at the PR step.
	rw, err := s.prRework(ctx, item.ID)
	if err != nil {
		return fmt.Errorf("read the rework record: %w", err)
	}
	if rw == nil && !atOpenPRStep(tmpl, item.CurrentStepID) {
		return nil
	}
	if err := s.checkPublishRole(ctx, tmpl, caller); err != nil {
		return err
	}
	return s.requireNoOpenPR(ctx, inst, item)
}

// requireNoOpenPR refuses unless the GitHub pull request of item is closed
// without having been merged, or item has none. It goes by the live pull
// request, because the item's fields may be out of date.
func (s *Service) requireNoOpenPR(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem) error {
	links, err := s.store.ListExternalLinks(ctx, item.ID)
	if err != nil {
		return err
	}
	// Falls back to the fields, which are all there is if Flow opened a pull
	// request but failed to store the link.
	repo, num, ok := resolveLinkedNumber(ctx, s.store, inst, item, "github", "pull_request")
	if !ok {
		for _, l := range links {
			if l.Adapter == "github" && l.ServiceType == "pull_request" {
				return fmt.Errorf("%w: cannot tell which pull request the item's link %q means, so Flow cannot check that it is closed. The item has not moved", domain.ErrInvalidState, l.ExternalID)
			}
		}
		return nil
	}
	ref := fmt.Sprintf("%s#%d", repo, num)
	access, err := s.upstreamPRAccess(inst, item)
	if err != nil {
		return fmt.Errorf("%w: github adapter not configured, so Flow cannot check that pull request %s is closed. The item has not moved", domain.ErrRuntimeUnavailable, ref)
	}
	pr, err := access.get(ctx, repo, num)
	switch {
	case err != nil:
		return fmt.Errorf("%w: could not check that pull request %s is closed. The item has not moved; try again in a minute: %w", domain.ErrHookFailed, ref, err)
	case pr.Merged:
		return fmt.Errorf("%w: pull request %s is merged. Run `flow items sync %s` instead", domain.ErrInvalidState, ref, item.ID)
	case pr.State == "open":
		return fmt.Errorf("%w: pull request %s is still open. Run `flow items close-pr %s --comment \"<why>\"` first, then try again", domain.ErrInvalidState, ref, item.ID)
	case pr.State != "closed":
		return fmt.Errorf("%w: GitHub did not report whether pull request %s is closed. The item has not moved", domain.ErrInvalidState, ref)
	}
	return nil
}
