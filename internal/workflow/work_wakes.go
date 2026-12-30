// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/background"
	"github.com/Work-Fort/Flow/internal/domain"
)

// Work wakes: Flow wakes an agent when work waits for it, without relying on a
// chat mention. An agent is woken when an item is assigned to it, and an
// instance's lead when an item enters a gate or a review step (the step a
// hand-in leads to). Nobody is woken for what they did themselves.

// Events of a WorkWake.
const (
	WorkWakeAssigned = domain.WorkWakeAssigned
	WorkWakeReview   = domain.WorkWakeReview
)

// WorkWake is work waiting for an agent.
type WorkWake struct {
	AgentID    string
	Event      string
	WorkItemID string
	InstanceID string
	StepID     string
	// Name is the wake's short name, Prompt the text of the turn it starts.
	Name, Prompt string
}

// workWakeState is the Service's part of the work wakes.
type workWakeState struct {
	wake func(context.Context, WorkWake)
	wg   background.Group
	// warned holds the instances logged as having no lead.
	warned sync.Map
}

// WithWorkWakes sets what queues the wakes of agents that work waits for. Its
// context carries the caller who made the work wait. Without it nobody is
// woken.
func (s *Service) WithWorkWakes(wake func(context.Context, WorkWake)) *Service {
	s.workWakes.wake = wake
	return s
}

// WaitWorkWakes waits for the work wakes being queued.
func (s *Service) WaitWorkWakes() { s.workWakes.wg.Wait() }

// workWake queues w in the background: it can neither delay nor fail the
// change that caused it.
func (s *Service) workWake(ctx context.Context, w WorkWake) {
	if s.workWakes.wake == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	s.workWakes.wg.Go(func() { s.workWakes.wake(ctx, w) })
}

// wakeAssignee wakes the agent item was just assigned to. People and the
// instance's workers, which start per item, are not woken.
func (s *Service) wakeAssignee(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem) {
	if s.workWakes.wake == nil || strings.TrimSpace(item.AssignedAgentID) == "" {
		return
	}
	agent := strings.TrimSpace(s.NormalizeAssignee(ctx, item.AssignedAgentID))
	names := s.AssigneeAliases(ctx, agent)
	if cfg, ok := runtimeConfig(inst); ok && slices.ContainsFunc(cfg.WorkerIdentity, func(w string) bool {
		return slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, w) })
	}) {
		return
	}
	for _, p := range s.listPrincipals(ctx) {
		if p.Principal == agent && p.Kind == "user" {
			return
		}
	}
	s.workWake(ctx, WorkWake{
		AgentID: agent, Event: WorkWakeAssigned, WorkItemID: item.ID, InstanceID: inst.ID, StepID: item.CurrentStepID,
		Name:   "assigned: " + item.ID,
		Prompt: fmt.Sprintf("Flow work item %s was assigned to you.", itemLabel(item)),
	})
}

// wakeLead wakes the lead of inst when item entered a gate or review step.
// actor is who moved it.
func (s *Service) wakeLead(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, stepID, actor string) {
	if s.workWakes.wake == nil || !needsLead(tmpl, stepID) {
		return
	}
	if inst.Lead == "" {
		if _, logged := s.workWakes.warned.LoadOrStore(inst.ID, true); !logged {
			log.Warn("nobody is woken for the instance's gates and reviews: it has no lead", "instance", inst.ID, "key", inst.Key, "work_item", item.ID)
		}
		return
	}
	lead := s.NormalizeAssignee(ctx, inst.Lead)
	if actor != "" && lead == s.NormalizeAssignee(ctx, actor) {
		return
	}
	name := stepID
	if st := findStep(tmpl, stepID); st != nil {
		name = firstNonEmpty(st.Name, st.Key, stepID)
	}
	s.workWake(ctx, WorkWake{
		AgentID: lead, Event: WorkWakeReview, WorkItemID: item.ID, InstanceID: inst.ID, StepID: stepID,
		Name: "review: " + item.ID,
		// The agent may read this long after its runner took the wake.
		Prompt: fmt.Sprintf("Flow work item %s is at %q and waits for your review. Skip this if the item is no longer at step %s (check with: flow items get %s).",
			itemLabel(item), name, stepID, item.ID),
	})
}

// wakeForNewItem wakes who a new item waits for: the lead when its first step
// needs one, and its assignee. The agent woken, if any, is woken already.
func (s *Service) wakeForNewItem(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, woken string) {
	s.wakeLead(ctx, tmpl, inst, item, item.CurrentStepID, woken)
	assignee := s.NormalizeAssignee(ctx, item.AssignedAgentID)
	leadWoken := needsLead(tmpl, item.CurrentStepID) && assignee == s.NormalizeAssignee(ctx, inst.Lead)
	if assignee != s.NormalizeAssignee(ctx, woken) && !leadWoken {
		s.wakeAssignee(ctx, inst, item)
	}
}

// needsLead reports whether items at stepID wait for the instance's lead: at a
// gate, or at the step a hand-in leads to.
func needsLead(tmpl *domain.WorkflowTemplate, stepID string) bool {
	if st := findStep(tmpl, stepID); st != nil && st.Type == domain.StepTypeGate {
		return true
	}
	return slices.ContainsFunc(tmpl.Transitions, func(tr domain.Transition) bool {
		return tr.ToStepID == stepID && transitionHasAction(tmpl, tr.ID, actionRequireCommits)
	})
}

// InstanceLeadWarning says that inst has gate or review steps but no lead to
// wake for them, or is "".
func (s *Service) InstanceLeadWarning(ctx context.Context, inst *domain.WorkflowInstance) string {
	if s == nil || inst.Lead != "" {
		return ""
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return ""
	}
	for _, st := range tmpl.Steps {
		if needsLead(tmpl, st.ID) {
			return fmt.Sprintf("no lead is set: nobody is woken when an item enters %q. Set one with: flow instances update %s --lead <hive-agent-id>",
				firstNonEmpty(st.Name, st.Key, st.ID), firstNonEmpty(inst.Key, inst.ID))
		}
	}
	return ""
}
