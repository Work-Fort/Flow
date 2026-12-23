// SPDX-License-Identifier: Apache-2.0
package domain

import "fmt"

// ErrForeignStep is returned when a move would take a work item to a step that
// its template does not have.
var ErrForeignStep = fmt.Errorf("%w: the step is not a step of the item's template", ErrInvalidState)

// HasStep reports whether id is a step of t.
func (t *WorkflowTemplate) HasStep(id string) bool {
	for i := range t.Steps {
		if t.Steps[i].ID == id {
			return true
		}
	}
	return false
}

// ValidateTemplateRefs checks that t refers only to its own steps and
// transitions: the rejection steps of its gates, both ends of its transitions
// and the transitions of its integration hooks.
func ValidateTemplateRefs(t *WorkflowTemplate) error {
	for _, s := range t.Steps {
		if a := s.Approval; a != nil && a.RejectionStepID != "" && !t.HasStep(a.RejectionStepID) {
			return fmt.Errorf("%w: step %q: approval.rejection_step_id %q is not a step of this template", ErrValidation, s.Key, a.RejectionStepID)
		}
	}
	transitions := make(map[string]bool, len(t.Transitions))
	for _, tr := range t.Transitions {
		transitions[tr.ID] = true
		if !t.HasStep(tr.FromStepID) {
			return fmt.Errorf("%w: transition %q: from_step_id %q is not a step of this template", ErrValidation, tr.Key, tr.FromStepID)
		}
		if !t.HasStep(tr.ToStepID) {
			return fmt.Errorf("%w: transition %q: to_step_id %q is not a step of this template", ErrValidation, tr.Key, tr.ToStepID)
		}
	}
	for i, h := range t.IntegrationHooks {
		if h.TransitionID != "" && !transitions[h.TransitionID] {
			return fmt.Errorf("%w: integration_hooks[%d] (%s %s): transition_id %q is not a transition of this template", ErrValidation, i, h.AdapterType, h.Action, h.TransitionID)
		}
	}
	return nil
}
