// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// approvedRelease is a gate's saved subject and the approvals that let it
// through.
type approvedRelease struct {
	subject   *domain.GateSubject
	approvals []*domain.Approval
}

// addTo adds the whole target and who approved it to an audit payload.
func (r *approvedRelease) addTo(payload map[string]any) {
	if r == nil {
		return
	}
	payload["subject"] = r.subject
	approvers := []map[string]any{}
	for _, a := range r.approvals {
		if a.Decision != domain.ApprovalDecisionApproved {
			continue
		}
		by := map[string]any{"approval_id": a.ID, "approver": a.AgentID}
		for k, v := range map[string]string{"kind": a.ApproverKind, "principal": a.ApproverPrincipal, "on_behalf_of": a.OnBehalfOf} {
			if v != "" {
				by[k] = v
			}
		}
		approvers = append(approvers, by)
	}
	payload["approved_by"] = approvers
}

// promoteRelease runs a promote_release hook: it makes the subject saved at the
// gate live, never anything read from the item's fields. The item is still at
// the gate, so after a failure (also a lost answer or a restart) approving again
// sends the same target, which the forge takes once. If another release went
// live meanwhile, the item enters the gate again and needs a new approval.
func (s *Service) promoteRelease(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, h domain.IntegrationHook, item *domain.WorkItem, ov hookOverrides) error {
	if ov.release == nil || ov.release.subject == nil {
		return fmt.Errorf("%w: only the approval of a saved subject can release it", domain.ErrInvalidState)
	}
	p, ok := s.forges.Promoter(h.AdapterType)
	if !ok {
		return fmt.Errorf("%w: %s is not configured, so nothing was released", domain.ErrRuntimeUnavailable, h.AdapterType)
	}
	revision, err := p.PromoteRelease(ctx, ov.release.subject)
	if errors.Is(err, domain.ErrReleaseStale) {
		if rerr := s.reenterGate(ctx, tmpl, inst, item, ov.release.subject, ov.actor); rerr != nil {
			return fmt.Errorf("%w. The item needs a new approval, but Flow could not save what it would now replace; approve again to try that again: %w", err, rerr)
		}
		return fmt.Errorf("%w. The item is at the gate again and needs a new approval: read GET /v1/items/%s/gate", err, item.ID)
	}
	if err != nil {
		return err
	}
	payload := map[string]any{"work_item_id": item.ID, "transition_id": h.TransitionID, "adapter": h.AdapterType, "revision": revision}
	ov.release.addTo(payload)
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventReleasePromoted, AgentID: ov.actor, WorkflowID: item.InstanceID, Payload: mustMarshalJSON(payload),
	})
	return nil
}

// reenterGate saves a new subject for an item that stays at its gate, as if it
// had just entered. Approvals of old no longer count.
func (s *Service) reenterGate(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, old *domain.GateSubject, actor string) error {
	step := item.CurrentStepID
	subject, err := s.resolveGateSubject(ctx, tmpl, item, step)
	if err != nil {
		return err
	}
	moved, err := s.store.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{
		CurrentStepID: &step, ExpectedStepID: &step, ExpectedSubjectID: &old.ID, GateSubject: subject,
	})
	if err != nil {
		return err
	}
	*item = *moved
	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type: domain.AuditEventGateSubjectFrozen, AgentID: actor, WorkflowID: item.InstanceID,
		Payload: mustMarshalJSON(map[string]any{"work_item_id": item.ID, "subject": subject, "replaces": old.ID}),
	})
	return nil
}
