// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/Work-Fort/Flow/internal/domain"
)

// CheckTemplateChange refuses, with domain.ErrPermissionDenied, a change from old
// to next that makes a gate which names its approvers easier to pass, unless the
// caller is a person who signed in themselves. A nil next deletes the template.
func (s *Service) CheckTemplateChange(ctx context.Context, old, next *domain.WorkflowTemplate, authMethod string, who Approver) error {
	weakened, err := s.weakenedGate(ctx, old, next)
	if err != nil || weakened == "" {
		return err
	}
	if err := s.VerifiedPerson(ctx, authMethod, who); err != nil {
		return fmt.Errorf("%s: %w", weakened, err)
	}
	return nil
}

// weakenedGate says how next weakens a gate of old, or "".
func (s *Service) weakenedGate(ctx context.Context, old, next *domain.WorkflowTemplate) (string, error) {
	for _, gate := range gatesOf(old, pinsIdentity) {
		name := "the gate " + firstNonEmpty(gate.Name, gate.Key)
		var now *domain.Step
		if next != nil {
			now = findStep(next, gate.ID)
		}
		if now == nil {
			open, err := s.hasOpenItems(ctx, old)
			if err != nil {
				return "", err
			}
			if open {
				return "deleting " + name + " while items are open", nil
			}
			continue
		}
		if now.Type != domain.StepTypeGate || now.Approval == nil {
			return name + " would no longer need an approval", nil
		}
		a, b := gate.Approval, now.Approval
		switch {
		case a.HumanOnly && !b.HumanOnly:
			return name + " would no longer need a person", nil
		case len(a.AllowedApprovers) > 0 && !narrows(a.AllowedApprovers, b.AllowedApprovers):
			return name + " would let others approve", nil
		case b.RequiredApprovers < a.RequiredApprovers:
			return name + " would need fewer approvers", nil
		case a.Mode == domain.ApprovalModeUnanimous && b.Mode != a.Mode:
			return name + " would no longer be unanimous", nil
		case a.Subject != nil && !reflect.DeepEqual(a.Subject, b.Subject):
			return name + " would approve something else", nil
		case a.NoSelfApproval && !b.NoSelfApproval, a.RequireSignature && !b.RequireSignature,
			a.ApproverRoleID != "" && a.ApproverRoleID != b.ApproverRoleID:
			return name + " would check its approvers less", nil
		case a.RejectionStepID != b.RejectionStepID:
			return name + " would reject to another step", nil
		}
		for _, tr := range next.Transitions {
			if tr.FromStepID == gate.ID && closesWithoutPublishing(next, tr.ID) && !closesWithoutPublishing(old, tr.ID) {
				return name + " could be left without an approval", nil
			}
		}
		was, wasPublic := around(old, gate.ID)
		is, isPublic := around(next, gate.ID)
		for _, id := range sortedKeys(is) {
			if !was[id] && findStep(old, id) != nil {
				return fmt.Sprintf("%s could be passed by on the way to %s", name, id), nil
			}
		}
		for _, id := range sortedKeys(isPublic) {
			if !wasPublic[id] {
				return fmt.Sprintf("the transition %s would publish without %s", id, name), nil
			}
		}
	}
	return "", nil
}

// narrows reports whether every name in now is also in was, ignoring case, and
// there is one.
func narrows(was, now []string) bool {
	return len(now) > 0 && !slices.ContainsFunc(now, func(n string) bool {
		return !slices.ContainsFunc(was, func(w string) bool { return strings.EqualFold(strings.TrimSpace(w), strings.TrimSpace(n)) })
	})
}

// around returns the steps an item can reach without leaving gateID, and the
// transitions among them that publish. Closing without publishing is no way on.
func around(tmpl *domain.WorkflowTemplate, gateID string) (steps, public map[string]bool) {
	steps, public = map[string]bool{}, map[string]bool{}
	first := firstStep(tmpl)
	if first == nil {
		return steps, public
	}
	steps[first.ID] = true
	for queue := []string{first.ID}; len(queue) > 0; {
		id := queue[0]
		queue = queue[1:]
		if id == gateID {
			continue
		}
		for _, tr := range tmpl.Transitions {
			if tr.FromStepID != id || closesWithoutPublishing(tmpl, tr.ID) {
				continue
			}
			if publishes(tmpl, tr.ID) {
				public[tr.ID] = true
			}
			if !steps[tr.ToStepID] {
				steps[tr.ToStepID] = true
				queue = append(queue, tr.ToStepID)
			}
		}
	}
	return steps, public
}

// hasOpenItems reports whether an item of tmpl is not at a final step.
func (s *Service) hasOpenItems(ctx context.Context, tmpl *domain.WorkflowTemplate) (bool, error) {
	instances, err := s.store.ListInstances(ctx, "")
	if err != nil {
		return false, err
	}
	final := finalSteps(tmpl)
	for _, inst := range instances {
		if inst.TemplateID != tmpl.ID {
			continue
		}
		items, err := s.store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return false, err
		}
		if slices.ContainsFunc(items, func(w *domain.WorkItem) bool { return !final[w.CurrentStepID] }) {
			return true, nil
		}
	}
	return false, nil
}
