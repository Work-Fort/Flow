// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Work-Fort/Flow/internal/domain"
)

// inProgressStepKey and inProgressStepID name the steps an iceboxed item may
// not enter: starting work on it needs it taken out of the icebox first.
const (
	inProgressStepKey = "in_progress"
	inProgressStepID  = "stp_df_in_progress"
)

// refuseIceboxStart refuses to move an icebox item into an in-progress step.
func refuseIceboxStart(tmpl *domain.WorkflowTemplate, w *domain.WorkItem, toStepID string) error {
	if w.Bucket != domain.BucketIcebox {
		return nil
	}
	starts := toStepID == inProgressStepID
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == toStepID && tmpl.Steps[i].Key == inProgressStepKey {
			starts = true
		}
	}
	if !starts {
		return nil
	}
	return fmt.Errorf("%w: work item %s is in the icebox; un-icebox it before starting it", domain.ErrGuardDenied, w.ID)
}

// guardItem is the item part of a guard context, with the item's planning
// place so templates can guard on it (item.milestone_status == "active",
// item.milestone_position == 1, item.bucket != "icebox", ...).
func (s *Service) guardItem(ctx context.Context, w *domain.WorkItem, fields map[string]any) domain.GuardItem {
	gi := domain.GuardItem{
		Title:       w.Title,
		Priority:    string(w.Priority),
		Step:        w.CurrentStepID,
		Fields:      fields,
		MilestoneID: w.MilestoneID,
		Bucket:      string(w.Bucket),
		Rank:        w.Rank,
	}
	if gi.Bucket == "" {
		gi.Bucket = string(domain.BucketBacklog)
	}
	if w.MilestoneID != "" {
		if m, err := s.store.GetMilestone(ctx, w.MilestoneID); err == nil {
			gi.MilestoneKey, gi.MilestoneStatus, gi.MilestonePosition = m.Key, string(m.Status), m.Position
		}
	}
	return gi
}

func milestoneAudit(m *domain.Milestone, ty domain.AuditEventType, actor string, extra map[string]any) domain.AuditEvent {
	payload := map[string]any{
		"milestone_id":  m.ID,
		"milestone_key": m.Key,
		"scope_type":    m.ScopeType,
		"scope_id":      m.ScopeID,
		"status":        m.Status,
		"position":      m.Position,
	}
	for k, v := range extra {
		payload[k] = v
	}
	e := domain.AuditEvent{Type: ty, AgentID: actor, Payload: mustMarshalJSON(payload)}
	return e
}

func (s *Service) recordMilestoneAudit(ctx context.Context, m *domain.Milestone, e domain.AuditEvent) {
	if m.ScopeType == domain.MilestoneScopeProject {
		if p, err := s.store.GetProject(ctx, m.ScopeID); err == nil && p != nil {
			e.Project = p.Name
		}
	}
	_ = s.store.RecordAuditEvent(ctx, &e)
}

// CreateMilestone stores m as the last milestone of its status in its scope.
func (s *Service) CreateMilestone(ctx context.Context, m *domain.Milestone, actor string) error {
	if err := s.store.CreateMilestone(ctx, m); err != nil {
		return err
	}
	s.recordMilestoneAudit(ctx, m, milestoneAudit(m, domain.AuditEventMilestoneCreated, actor, nil))
	return nil
}

// ActivateMilestone makes a milestone active at position (0 appends it).
func (s *Service) ActivateMilestone(ctx context.Context, id string, position int, actor string) (*domain.Milestone, error) {
	m, err := s.store.ActivateMilestone(ctx, id, position)
	if err != nil {
		return nil, err
	}
	s.recordMilestoneAudit(ctx, m, milestoneAudit(m, domain.AuditEventMilestoneActivated, actor, nil))
	return m, nil
}

// CompleteMilestone completes a milestone, carrying its open items over.
func (s *Service) CompleteMilestone(ctx context.Context, id string, req domain.CompleteMilestoneRequest, actor string) (*domain.MilestoneCompletion, error) {
	res, err := s.store.CompleteMilestone(ctx, id, req)
	if err != nil {
		return nil, err
	}
	s.recordMilestoneAudit(ctx, res.Milestone, milestoneAudit(res.Milestone, domain.AuditEventMilestoneCompleted, actor, map[string]any{
		"carry_over_milestone_id": res.CarryOverMilestoneID,
		"carried_items":           res.CarriedItems,
		"promoted_milestone_id":   res.PromotedMilestoneID,
	}))
	return res, nil
}

// ReorderMilestones sets the order of the active or planned milestones of a
// scope.
func (s *Service) ReorderMilestones(ctx context.Context, scopeType domain.MilestoneScopeType, scopeID string, status domain.MilestoneStatus, ids []string, actor string) ([]*domain.Milestone, error) {
	list, err := s.store.ReorderMilestones(ctx, scopeType, scopeID, status, ids)
	if err != nil {
		return nil, err
	}
	if len(list) > 0 {
		s.recordMilestoneAudit(ctx, list[0], milestoneAudit(list[0], domain.AuditEventMilestoneReordered, actor, map[string]any{
			"milestone_ids": ids,
		}))
	}
	return list, nil
}

// DeleteMilestone removes a milestone; its items become unassigned.
func (s *Service) DeleteMilestone(ctx context.Context, id string, actor string) error {
	m, err := s.store.GetMilestone(ctx, id)
	if err != nil {
		return err
	}
	if err := s.store.DeleteMilestone(ctx, id); err != nil {
		return err
	}
	s.recordMilestoneAudit(ctx, m, milestoneAudit(m, domain.AuditEventMilestoneDeleted, actor, nil))
	return nil
}

// itemFields decodes w's fields for a guard context; nil if they are not an
// object.
func itemFields(w *domain.WorkItem) map[string]any {
	if len(w.Fields) == 0 {
		return nil
	}
	var fields map[string]any
	if err := json.Unmarshal(w.Fields, &fields); err != nil {
		return nil
	}
	return fields
}

// linkAudit is a link event of parent, naming the child.
func linkAudit(parent, child *domain.Milestone, ty domain.AuditEventType, actor string) domain.AuditEvent {
	return milestoneAudit(parent, ty, actor, map[string]any{
		"child_milestone_id":  child.ID,
		"child_milestone_key": child.Key,
		"child_scope_type":    child.ScopeType,
		"child_scope_id":      child.ScopeID,
	})
}

// LinkMilestone links child below parent, so parent's item rollup includes
// child's items.
func (s *Service) LinkMilestone(ctx context.Context, parentID, childID, actor string) error {
	if err := s.store.LinkMilestone(ctx, parentID, childID); err != nil {
		return err
	}
	parent, err := s.store.GetMilestone(ctx, parentID)
	if err != nil {
		return nil
	}
	child, err := s.store.GetMilestone(ctx, childID)
	if err != nil {
		return nil
	}
	s.recordMilestoneAudit(ctx, parent, linkAudit(parent, child, domain.AuditEventMilestoneLinked, actor))
	return nil
}

// UnlinkMilestone removes the link of child below parent.
func (s *Service) UnlinkMilestone(ctx context.Context, parentID, childID, actor string) error {
	parent, err := s.store.GetMilestone(ctx, parentID)
	if err != nil {
		return err
	}
	child, childErr := s.store.GetMilestone(ctx, childID)
	if err := s.store.UnlinkMilestone(ctx, parentID, childID); err != nil {
		return err
	}
	if childErr != nil {
		child = &domain.Milestone{ID: childID}
	}
	s.recordMilestoneAudit(ctx, parent, linkAudit(parent, child, domain.AuditEventMilestoneUnlinked, actor))
	return nil
}
