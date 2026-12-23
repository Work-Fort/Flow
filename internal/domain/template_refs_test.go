// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateTemplateRefs(t *testing.T) {
	valid := func() *WorkflowTemplate {
		return &WorkflowTemplate{
			Steps: []Step{
				{ID: "s1", Key: "todo", Type: StepTypeTask},
				{ID: "s2", Key: "review", Type: StepTypeGate, Approval: &ApprovalConfig{RejectionStepID: "s1"}},
			},
			Transitions:      []Transition{{ID: "t1", Key: "submit", FromStepID: "s1", ToStepID: "s2"}},
			IntegrationHooks: []IntegrationHook{{TransitionID: "t1", AdapterType: "sharkfin", Action: "post"}},
		}
	}
	if err := ValidateTemplateRefs(valid()); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		change func(*WorkflowTemplate)
		want   string
	}{
		"rejection step": {func(w *WorkflowTemplate) { w.Steps[1].Approval.RejectionStepID = "other" }, `step "review": approval.rejection_step_id "other"`},
		"from":           {func(w *WorkflowTemplate) { w.Transitions[0].FromStepID = "other" }, `transition "submit": from_step_id "other"`},
		"to":             {func(w *WorkflowTemplate) { w.Transitions[0].ToStepID = "other" }, `transition "submit": to_step_id "other"`},
		"hook":           {func(w *WorkflowTemplate) { w.IntegrationHooks[0].TransitionID = "other" }, `transition_id "other"`},
	} {
		w := valid()
		c.change(w)
		if err := ValidateTemplateRefs(w); !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", name, err, c.want)
		}
	}
}
