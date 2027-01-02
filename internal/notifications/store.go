// SPDX-License-Identifier: Apache-2.0
package notifications

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Store is a domain.Store that writes the notification stream as work items
// change, whatever path changes them (REST, MCP, the workflow engine,
// webhooks), and publishes the new rows on its hub:
//
//   - an item created, moved to another step, or (re)assigned, at a step
//     that is not terminal, notifies its assignee and, at a gate with an
//     approver role, the holders of that role;
//   - an item that moves to another step (terminal or not) first has all of
//     its active notifications dismissed;
//   - an item reassigned away from someone has their notifications
//     dismissed for them;
//   - an item at a blocked step notifies nobody: it waits for someone else;
//   - an approval or rejection dismisses the item for the approver.
//
// Work items are never deleted (an instance with items cannot be deleted).
//
// Notification failures are logged and never fail the store call.
type Store struct {
	domain.Store
	hub *Hub
	now func() time.Time
}

// WrapStore returns base wrapped so that work item changes write the
// notification stream, with a new hub.
func WrapStore(base domain.Store) *Store {
	return &Store{Store: base, hub: NewHub(), now: time.Now}
}

// Hub returns the hub new rows are published on.
func (s *Store) Hub() *Hub { return s.hub }

// Base returns the wrapped store.
func (s *Store) Base() domain.Store { return s.Store }

// CreateWorkItem creates w and notifies its recipients.
func (s *Store) CreateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	if err := s.Store.CreateWorkItem(ctx, w); err != nil {
		return err
	}
	s.itemChanged(ctx, nil, w)
	return nil
}

// CreatePlacedWorkItem creates w and notifies its recipients.
func (s *Store) CreatePlacedWorkItem(ctx context.Context, w *domain.WorkItem, p *domain.WorkItemPlacement) error {
	if err := s.Store.CreatePlacedWorkItem(ctx, w, p); err != nil {
		return err
	}
	s.itemChanged(ctx, nil, w)
	return nil
}

// UpdateWorkItem updates w and, when its step or assignee changed, updates
// its notifications.
func (s *Store) UpdateWorkItem(ctx context.Context, w *domain.WorkItem) error {
	before, _ := s.Store.GetWorkItem(ctx, w.ID)
	if err := s.Store.UpdateWorkItem(ctx, w); err != nil {
		return err
	}
	if before != nil {
		s.itemChanged(ctx, before, w)
		s.dueChanged(before, w)
	}
	return nil
}

// PatchWorkItem patches the item and, when its step or assignee changed,
// updates its notifications.
func (s *Store) PatchWorkItem(ctx context.Context, id string, p *domain.WorkItemPatch) (*domain.WorkItem, error) {
	var before *domain.WorkItem
	moves := p != nil && (p.AssignedAgentID != nil || p.CurrentStepID != nil)
	if moves || p != nil && (p.Fields != nil || p.FieldsPatch != nil) {
		before, _ = s.Store.GetWorkItem(ctx, id)
	}
	after, err := s.Store.PatchWorkItem(ctx, id, p)
	if err != nil {
		return nil, err
	}
	if before != nil {
		if moves {
			s.itemChanged(ctx, before, after)
		}
		s.dueChanged(before, after)
	}
	return after, nil
}

// SetBadgeDueWithin stores the window and refreshes the user's badges.
func (s *Store) SetBadgeDueWithin(ctx context.Context, principal string, d *time.Duration) error {
	if err := s.Store.SetBadgeDueWithin(ctx, principal, d); err != nil {
		return err
	}
	s.hub.Publish(&domain.Notification{Kind: KindRefresh, RecipientPrincipal: domain.PreferencePrincipal(principal)})
	return nil
}

// dueChanged refreshes the badges that depend on due times when the item's
// changed, which notifies nobody.
func (s *Store) dueChanged(before, after *domain.WorkItem) {
	was, _ := domain.ItemDueAt(before.Fields)
	is, _ := domain.ItemDueAt(after.Fields)
	if !was.Equal(is) {
		s.hub.Publish(&domain.Notification{Kind: KindRefresh, WorkItemID: after.ID, StepID: after.CurrentStepID})
	}
}

// RecordApproval records a and dismisses the item for the approver.
func (s *Store) RecordApproval(ctx context.Context, a *domain.Approval) error {
	if err := s.Store.RecordApproval(ctx, a); err != nil {
		return err
	}
	s.approverDecided(ctx, a)
	return nil
}

// itemContext is what notifications of an item need.
type itemContext struct {
	inst     *domain.WorkflowInstance
	step     *domain.Step
	terminal bool
}

func (s *Store) loadItemContext(ctx context.Context, w *domain.WorkItem) (*itemContext, error) {
	inst, err := s.Store.GetInstance(ctx, w.InstanceID)
	if err != nil {
		return nil, err
	}
	ic := &itemContext{inst: inst}
	tmpl, err := s.Store.GetTemplate(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		return ic, nil
	}
	if err != nil {
		return nil, err
	}
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == w.CurrentStepID {
			ic.step = &tmpl.Steps[i]
		}
	}
	ic.terminal = true
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID == w.CurrentStepID {
			ic.terminal = false
			break
		}
	}
	return ic, nil
}

func sameAssignee(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// itemChanged updates the notifications of an item that was created (before
// is nil) or updated from before to after.
func (s *Store) itemChanged(ctx context.Context, before, after *domain.WorkItem) {
	stepChanged := before == nil || before.CurrentStepID != after.CurrentStepID
	assigneeChanged := before == nil || !sameAssignee(before.AssignedAgentID, after.AssignedAgentID)
	if !stepChanged && !assigneeChanged {
		return
	}
	ctx = context.WithoutCancel(ctx)
	// A blocked item has no notification whose dismissal would tell the
	// streams to count again, and counts itself once it is nearly due.
	if domain.IsBlockedStep(after.CurrentStepID) || before != nil && domain.IsBlockedStep(before.CurrentStepID) {
		defer s.hub.Publish(&domain.Notification{Kind: KindRefresh, WorkItemID: after.ID, StepID: domain.HumanActionBlockedStepID})
	}
	switch {
	case before == nil:
	case stepChanged:
		s.dismiss(ctx, after, domain.NotificationDismissFilter{WorkItemID: after.ID}, "")
	case strings.TrimSpace(before.AssignedAgentID) != "":
		old := strings.TrimSpace(before.AssignedAgentID)
		s.dismiss(ctx, after, domain.NotificationDismissFilter{WorkItemID: after.ID, Principals: []string{old}}, old)
	}

	ic, err := s.loadItemContext(ctx, after)
	if err != nil {
		log.Warn("notifications: load work item context", "work_item", after.ID, "err", err)
		return
	}
	if ic.step == nil || ic.terminal || domain.IsBlockedStep(ic.step.ID) {
		return
	}
	if assignee := strings.TrimSpace(after.AssignedAgentID); assignee != "" {
		s.notify(ctx, after, ic, &domain.Notification{
			RecipientPrincipal: assignee,
			Action:             domain.NotificationActionAssigned,
			Body:               "Assigned to you · " + ic.step.Name,
		})
	}
	if stepChanged && ic.step.Type == domain.StepTypeGate && ic.step.Approval != nil && ic.step.Approval.ApproverRoleID != "" {
		s.notify(ctx, after, ic, &domain.Notification{
			TargetRole: ic.step.Approval.ApproverRoleID,
			Action:     domain.NotificationActionApproval,
			Body:       "Waiting for your approval · " + ic.step.Name,
		})
	}
}

// Route is the Scope deep link of a work item (as POST /v1/refs returns).
func Route(workItemID, projectID string) string {
	link := "/flow/work-items/" + url.PathEscape(workItemID)
	if projectID != "" {
		link += "?project_id=" + url.QueryEscape(projectID)
	}
	return link
}

// notify stores and publishes n, a notification of w.
func (s *Store) notify(ctx context.Context, w *domain.WorkItem, ic *itemContext, n *domain.Notification) {
	n.Kind = domain.NotificationKindNotification
	n.ProjectID = ic.inst.ProjectID
	n.InstanceID = w.InstanceID
	n.WorkItemID = w.ID
	n.Channel = w.ID
	n.StepID = w.CurrentStepID
	n.Title = strings.TrimSpace(w.Title)
	if n.Title == "" {
		n.Title = w.ID
	}
	n.Urgency = domain.NotificationUrgencyActive
	n.Route = Route(w.ID, ic.inst.ProjectID)
	n.SentAt = s.now()
	if err := s.Store.CreateNotification(ctx, n); err != nil {
		log.Warn("notifications: store notification", "work_item", w.ID, "err", err)
		return
	}
	s.hub.Publish(n)
}

// dismiss dismisses the active notifications f selects and, when there were
// any, stores and publishes a dismiss for recipient (everyone when empty).
func (s *Store) dismiss(ctx context.Context, w *domain.WorkItem, f domain.NotificationDismissFilter, recipient string) {
	now := s.now()
	upTo, err := s.Store.DismissNotifications(ctx, f, now)
	if err != nil {
		log.Warn("notifications: dismiss", "work_item", w.ID, "err", err)
		return
	}
	if upTo == 0 {
		return
	}
	s.publishDismiss(ctx, w, recipient, upTo, now)
}

func (s *Store) publishDismiss(ctx context.Context, w *domain.WorkItem, recipient string, upTo int64, at time.Time) {
	d := &domain.Notification{
		Kind:               domain.NotificationKindDismiss,
		RecipientPrincipal: recipient,
		InstanceID:         w.InstanceID,
		WorkItemID:         w.ID,
		Channel:            w.ID,
		UpToID:             upTo,
		SentAt:             at,
	}
	if inst, err := s.Store.GetInstance(ctx, w.InstanceID); err == nil {
		d.ProjectID = inst.ProjectID
	}
	if err := s.Store.CreateNotification(ctx, d); err != nil {
		log.Warn("notifications: store dismiss", "work_item", w.ID, "err", err)
		return
	}
	s.hub.Publish(d)
}

// approverDecided dismisses, for the approver of a, the notifications of
// its item: their own ones for good, the gate's role notification only on
// their clients (other role holders may still have to decide).
func (s *Store) approverDecided(ctx context.Context, a *domain.Approval) {
	who := strings.TrimSpace(a.AgentID)
	if who == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	w, err := s.Store.GetWorkItem(ctx, a.WorkItemID)
	if err != nil {
		return
	}
	now := s.now()
	upTo, err := s.Store.DismissNotifications(ctx, domain.NotificationDismissFilter{WorkItemID: w.ID, Principals: []string{who}}, now)
	if err != nil {
		log.Warn("notifications: dismiss for approver", "work_item", w.ID, "err", err)
		return
	}
	active, err := s.Store.ListNotifications(ctx, domain.NotificationQuery{WorkItemID: w.ID, ActiveOnly: true})
	if err != nil {
		log.Warn("notifications: list for approver", "work_item", w.ID, "err", err)
		return
	}
	for _, n := range active {
		upTo = max(upTo, n.ID)
	}
	if upTo == 0 {
		return
	}
	s.publishDismiss(ctx, w, who, upTo, now)
}
