// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// checkApproval refuses an approval of w at its gate step that req's approver
// may not give, before anything is recorded, so that a denied approval neither
// counts nor moves the item. It returns the transition req names, if any.
// ApproveItem and GateDecisions share it.
func (s *Service) checkApproval(ctx context.Context, tmpl *domain.WorkflowTemplate, step *domain.Step, w *domain.WorkItem, req ApproveRequest) (*domain.Transition, error) {
	approver := firstNonEmpty(req.CallerID, req.AgentID)

	// Enforce no self-approval on gates requiring independent review (such as access-request).
	if step.Approval != nil && step.Approval.NoSelfApproval {
		if err := s.refuseOwnApproval(ctx, w, req.Approver, req.AgentID, req.CallerID); err != nil {
			return nil, err
		}
	}
	if err := s.checkGateIdentity(ctx, step, req.AuthMethod, req.Approver, approver); err != nil {
		return nil, err
	}
	if err := s.checkGateRole(ctx, step, req.AuthMethod, req.Groups, approver); err != nil {
		return nil, err
	}
	// Guards see the approver as actor.
	return s.checkApprover(ctx, tmpl, step, w, domain.GuardActor{AgentID: approver, Groups: req.Groups}, req.Approver, req.TransitionID)
}

// checkRejection refuses a rejection of w at its gate step that req's rejecter
// may not give, before anything is recorded. It returns the transition to the
// gate's rejection step, if it has one. RejectItem and GateDecisions share it.
func (s *Service) checkRejection(ctx context.Context, tmpl *domain.WorkflowTemplate, step *domain.Step, w *domain.WorkItem, req RejectRequest) (*domain.Transition, error) {
	rejecter := firstNonEmpty(req.CallerID, req.AgentID)
	if err := s.checkGateIdentity(ctx, step, req.AuthMethod, req.Approver, rejecter); err != nil {
		return nil, err
	}
	if err := s.checkGateRole(ctx, step, req.AuthMethod, req.Groups, rejecter); err != nil {
		return nil, err
	}

	if step.Approval != nil && step.Approval.RejectionStepID != "" && !tmpl.HasStep(step.Approval.RejectionStepID) {
		return nil, fmt.Errorf("%w: gate %q of template %q rejects to %s; set the gate's rejection step to a step of that template, then reject again",
			domain.ErrForeignStep, step.Key, tmpl.Name, step.Approval.RejectionStepID)
	}

	var rejTr *domain.Transition
	if step.Approval != nil && step.Approval.RejectionStepID != "" {
		for i := range tmpl.Transitions {
			tr := &tmpl.Transitions[i]
			if tr.FromStepID == w.CurrentStepID && tr.ToStepID == step.Approval.RejectionStepID && !closesWithoutPublishing(tmpl, tr.ID) {
				rejTr = tr
				break
			}
		}
	}
	if rejTr != nil {
		if err := domain.RequireFilled(rejTr.RequiredRoleID); err != nil {
			return nil, err
		}
	}
	if rejTr != nil && rejTr.Guard != "" {
		approved, rejected, err := s.approvalCounts(ctx, tmpl, w, &domain.Approval{AgentID: rejecter, Decision: domain.ApprovalDecisionRejected,
			ApproverKind: req.Approver.Kind, ApproverPrincipal: req.Approver.Principal})
		if err != nil {
			return nil, err
		}
		if err := s.evaluators.EvaluateGuard(rejTr.Guard, domain.GuardContext{
			Item:     s.guardItem(ctx, w, itemFields(w)),
			Actor:    domain.GuardActor{AgentID: rejecter, Groups: req.Groups},
			Approval: domain.GuardApproval{Count: approved, Rejections: rejected},
		}); err != nil {
			return nil, err
		}
	}
	return rejTr, nil
}

// checkGateRole refuses a caller without the gate's approver role, if it has one.
func (s *Service) checkGateRole(ctx context.Context, step *domain.Step, authMethod string, groups []string, agentID string) error {
	if step.Approval == nil || step.Approval.ApproverRoleID == "" {
		return nil
	}
	return s.checkApproverRole(ctx, authMethod, groups, agentID, step.Approval.ApproverRoleID)
}

// GateDecisions is what one caller may decide at an item's current gate.
type GateDecisions struct {
	CanApprove bool
	CanReject  bool
	// Subject is what an approval is for, if the gate has a subject.
	Subject *domain.GateSubject
	// RequireSignature: the gate refuses decisions without a signature. It does
	// not depend on what the caller may decide.
	RequireSignature bool
}

// GateDecisions reports whether ApproveItem would accept approve, and
// RejectItem reject, now. Nothing is recorded. Both are false when the item is
// not at a gate step. The caller's permission to decide (work_item:write) is
// the caller's to check. An error means the answer is unknown.
func (s *Service) GateDecisions(ctx context.Context, itemID string, approve ApproveRequest, reject RejectRequest) (GateDecisions, error) {
	var d GateDecisions
	w, err := s.store.GetWorkItem(ctx, itemID)
	if err != nil {
		return d, err
	}
	step, tmpl, _, err := s.loadCurrentContext(ctx, w)
	if err != nil || step == nil || step.Type != domain.StepTypeGate {
		return d, err
	}
	d.RequireSignature = requiresSignature(step)
	subject, err := s.currentSubject(ctx, step, w)
	if err == nil {
		_, err = s.checkApproval(ctx, tmpl, step, w, approve)
	}
	if d.CanApprove, err = decisionAllowed(err); err != nil {
		return GateDecisions{}, err
	}
	d.Subject = subject
	_, err = s.checkRejection(ctx, tmpl, step, w, reject)
	if d.CanReject, err = decisionAllowed(err); err != nil {
		return GateDecisions{}, err
	}
	return d, nil
}

// decisionAllowed turns the refusals of checkApproval and checkRejection into
// false: a denied role or guard, a guard that cannot be evaluated for the item,
// a rejection step of another template, and an agent Hive does not know. Other errors stay errors.
func decisionAllowed(err error) (bool, error) {
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, domain.ErrPermissionDenied), errors.Is(err, domain.ErrGuardDenied),
		errors.Is(err, domain.ErrInvalidGuard), errors.Is(err, domain.ErrNotFound), errors.Is(err, domain.ErrGateSubjectRefused),
		errors.Is(err, domain.ErrForeignStep):
		return false, nil
	}
	return false, err
}
