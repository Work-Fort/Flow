// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"maps"
	"slices"

	"github.com/Work-Fort/Flow/internal/domain"
)

// An instance's max_wip limits its active items: those past the template's
// first step and not at a final or blocked one, gates included. Only starting an item is
// refused; active items move freely. The store checks the limit in the
// transaction that moves the item (see domain.MaxWIPCheck); refuseOverMaxWIP
// only refuses early, before the transition's hooks have done anything.

// inactiveSteps returns the steps whose items are not active.
func inactiveSteps(tmpl *domain.WorkflowTemplate) []string {
	ids := finalSteps(tmpl)
	if first := firstStep(tmpl); first != nil {
		ids[first.ID] = true
	}
	for _, st := range tmpl.Steps {
		if domain.IsBlockedStep(st.ID) {
			ids[st.ID] = true
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

// startsActive reports whether moving item to toStepID makes it active.
func startsActive(tmpl *domain.WorkflowTemplate, item *domain.WorkItem, toStepID string) bool {
	first, final := firstStep(tmpl), finalSteps(tmpl)
	return !activeItem(first, final, item.CurrentStepID) && activeItem(first, final, toStepID)
}

// countActive counts the active items of an instance.
func (s *Service) countActive(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance) (int, error) {
	items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return 0, err
	}
	first, final := firstStep(tmpl), finalSteps(tmpl)
	n := 0
	for _, w := range items {
		if activeItem(first, final, w.CurrentStepID) {
			n++
		}
	}
	return n, nil
}

// refuseOverMaxWIP refuses to start item while the instance is at its max_wip.
func (s *Service) refuseOverMaxWIP(ctx context.Context, tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, item *domain.WorkItem, toStepID string) error {
	if inst.MaxWIP <= 0 || !startsActive(tmpl, item, toStepID) {
		return nil
	}
	n, err := s.countActive(ctx, tmpl, inst)
	if err != nil {
		return err
	}
	return domain.CheckMaxWIP(inst.ID, inst.MaxWIP, n)
}

// freesMaxWIP reports whether rec made room under the instance's max_wip.
func freesMaxWIP(tmpl *domain.WorkflowTemplate, inst *domain.WorkflowInstance, rec *domain.TransitionHistory) bool {
	if inst == nil || inst.MaxWIP <= 0 {
		return false
	}
	first, final := firstStep(tmpl), finalSteps(tmpl)
	return activeItem(first, final, rec.FromStepID) && !activeItem(first, final, rec.ToStepID)
}

// MaxWIPChanged starts, in the background, unblocked items that were waiting for
// room under an instance's old max_wip.
func (s *Service) MaxWIPChanged(ctx context.Context, instID string) {
	s.sweepUnblocked(context.WithoutCancel(ctx), instID, "")
}
