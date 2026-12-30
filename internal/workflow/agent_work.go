// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AgentHasWork reports whether work in Flow waits for agentID: an item
// assigned to it is under way (past the first step and not at a final one), or
// an item is at a gate or review step of an instance it leads. Items of
// instances that aren't active and items that wait for a person don't count.
func (s *Service) AgentHasWork(ctx context.Context, agentID string) (bool, error) {
	names := s.AssigneeAliases(ctx, agentID)
	is := func(who string) bool {
		who = strings.TrimSpace(who)
		return who != "" && slices.ContainsFunc(names, func(n string) bool { return strings.EqualFold(n, who) })
	}
	for _, name := range names {
		items, err := s.store.ListWorkItemsByAgent(ctx, name)
		if err != nil {
			return false, err
		}
		for _, w := range items {
			inst, tmpl, err := s.itemInstance(ctx, w)
			if err != nil {
				return false, err
			}
			if inst.Status != domain.InstanceStatusActive || !activeItem(firstStep(tmpl), finalSteps(tmpl), w.CurrentStepID) {
				continue
			}
			if waits, err := s.pausedOnHuman(ctx, w); err != nil || !waits {
				return err == nil, err
			}
		}
	}
	insts, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return false, err
	}
	for _, inst := range insts {
		if inst.Status != domain.InstanceStatusActive || !is(inst.Lead) {
			continue
		}
		tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return false, err
		}
		final := finalSteps(tmpl)
		for _, st := range tmpl.Steps {
			if final[st.ID] || !needsLead(tmpl, st.ID) {
				continue
			}
			items, err := s.store.ListWorkItems(ctx, inst.ID, st.ID, "", "")
			if err != nil {
				return false, err
			}
			for _, w := range items {
				if waits, err := s.pausedOnHuman(ctx, w); err != nil || !waits {
					return err == nil, err
				}
			}
		}
	}
	return false, nil
}

// pausedOnHuman reports whether w is paused on a person: its waiting_on_human
// field is set, or it has an open gate card.
func (s *Service) pausedOnHuman(ctx context.Context, w *domain.WorkItem) (bool, error) {
	if waitingOnHuman(w) {
		return true, nil
	}
	cards, err := s.store.ListGateCardsByWorkItem(ctx, w.ID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(cards, func(c *domain.GateCard) bool { return c.Status == domain.GateCardOpen }), nil
}
