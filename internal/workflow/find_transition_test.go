// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestFindTransition_ByIDOrKey(t *testing.T) {
	tmpl := &domain.WorkflowTemplate{Transitions: []domain.Transition{
		{ID: "trn_a", Key: "submit"},
		{ID: "submit_id", Key: "trn_a"}, // a key that equals another transition's ID
		{ID: "trn_c", Key: "review"},
	}}
	for ref, want := range map[string]string{"trn_a": "trn_a", "submit": "trn_a", "review": "trn_c", "submit_id": "submit_id"} {
		got := findTransition(tmpl, ref)
		if got == nil || got.ID != want {
			t.Errorf("findTransition(%q) = %v, want %s", ref, got, want)
		}
	}
	for _, ref := range []string{"", "nope"} {
		if got := findTransition(tmpl, ref); got != nil {
			t.Errorf("findTransition(%q) = %v, want nil", ref, got)
		}
	}
}
