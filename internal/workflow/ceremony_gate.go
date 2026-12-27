// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ceremonyActor is who moves an item whose gate needs a ceremony but no approval.
const ceremonyActor = "system:ceremony"

// AdvanceCeremonyGate moves the item on after a ceremony for its gate became
// READY, if the gate has its approvals too. Otherwise the approval that is still
// missing moves it. An item that isn't at stepID any more stays where it is.
func (s *Service) AdvanceCeremonyGate(ctx context.Context, workItemID, stepID string) error {
	w, err := s.store.GetWorkItem(ctx, workItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	step, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return err
	}
	if step == nil || step.ID != stepID || step.Approval == nil {
		return nil
	}
	subject, err := s.currentSubject(ctx, step, w)
	if err != nil {
		return err
	}
	if subject == nil || subject.Kind != domain.GateKindCeremony {
		return nil
	}
	approvals, err := s.stepApprovals(ctx, tmpl, w)
	if err != nil {
		return err
	}
	req := ApproveRequest{WorkItemID: w.ID, AgentID: ceremonyActor}
	var last *domain.Approval
	for _, a := range approvals {
		if a.Decision == domain.ApprovalDecisionApproved && (last == nil || !a.Timestamp.Before(last.Timestamp)) {
			last = a
		}
	}
	if last != nil {
		// The approver may have chosen a way out that the approval doesn't record.
		if len(approvalTargets(tmpl, step)) > 1 {
			log.Info("the ceremony is ready; the gate has several ways out, so an approver has to approve again", "work_item", w.ID, "step", step.ID)
			return nil
		}
		req.AgentID, req.Approver.Kind, req.Approver.Principal = last.AgentID, last.ApproverKind, last.ApproverPrincipal
	}
	return s.advanceApproved(ctx, gateAdvance{tmpl: tmpl, inst: inst, step: step, itemID: w.ID, req: req, subject: subject, subjectID: subject.ID})
}

// waitsForCeremony reports whether the step is a gate that only a READY ceremony
// opens.
func waitsForCeremony(tmpl *domain.WorkflowTemplate, stepID string) bool {
	st := findStep(tmpl, stepID)
	return st != nil && st.Type == domain.StepTypeGate && st.Approval != nil && st.Approval.Subject != nil &&
		st.Approval.Subject.Kind == domain.GateKindCeremony
}
