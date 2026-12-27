// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// TestCeremonyGate_NoSideDoor: neither a merged pull request nor a close that
// goes on to a working step takes an item past a gate that waits for a ceremony.
func TestCeremonyGate_NoSideDoor(t *testing.T) {
	ctx := context.Background()
	f := newCloseFixture(t, "stp_df_triage")
	const id = "tpl_cer"
	if err := f.store.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: id, Name: "cer", Version: 1,
		Steps: []domain.Step{
			{ID: "k_gate", TemplateID: id, Key: "gate", Name: "Gate", Type: domain.StepTypeGate,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, Subject: &domain.GateSubjectConfig{Kind: domain.GateKindCeremony}}},
			{ID: "k_work", TemplateID: id, Key: "work", Name: "Work", Type: domain.StepTypeTask, Position: 1},
			{ID: "k_done", TemplateID: id, Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "k_merge", TemplateID: id, Key: "merge_close", Name: "Merged", FromStepID: "k_gate", ToStepID: "k_done"},
			{ID: "k_skip", TemplateID: id, Key: "skip", Name: "Skip", FromStepID: "k_gate", ToStepID: "k_work"},
			{ID: "k_out", TemplateID: id, Key: "out", Name: "Out", FromStepID: "k_work", ToStepID: "k_done"},
		},
		IntegrationHooks: []domain.IntegrationHook{{ID: "k_hook", TemplateID: id, TransitionID: "k_skip", Event: "on_transition", AdapterType: "flow",
			Action: actionCloseWithoutPublishing, Config: json.RawMessage(`{}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_k", TemplateID: id, TemplateVersion: 1, TeamID: "t", Name: "k",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_k", InstanceID: "ins_k", AdapterType: "github", Config: json.RawMessage(`{"auto_close_on_pr_merge":true}`)}}}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_k", InstanceID: "ins_k", Title: "k", CurrentStepID: "k_gate"}); err != nil {
		t.Fatal(err)
	}
	w, moved, err := f.svc.HandleGitHubPRState(ctx, "wi_k", &domain.ForgePullRequest{Number: 5, State: "closed", Merged: true}, "system:test")
	if err != nil || moved || w.CurrentStepID != "k_gate" {
		t.Errorf("a merge: moved = %v, item = %+v, err = %v", moved, w, err)
	}
	req := leadClose()
	req.WorkItemID, req.TransitionID = "wi_k", "k_skip"
	if _, err := f.svc.TransitionItem(ctx, req); !errors.Is(err, domain.ErrGateRequiresApproval) {
		t.Errorf("a close to a working step: %v", err)
	}
}
