// SPDX-License-Identifier: Apache-2.0
package sqlite

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestStore_ForgePersistenceAndNoSelfApproval(t *testing.T) {
	ctx := context.Background()
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	tpl := &domain.WorkflowTemplate{
		ID:      "tpl_gate",
		Name:    "gate-test",
		Version: 1,
		Steps: []domain.Step{
			{ID: "stp_1", TemplateID: "tpl_gate", Key: "req", Name: "Req", Type: domain.StepTypeTask, Position: 0},
			{
				ID: "stp_2", TemplateID: "tpl_gate", Key: "gate", Name: "Gate", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{
					Mode: domain.ApprovalModeAny, RequiredApprovers: 1, NoSelfApproval: true,
				},
			},
		},
	}
	if err := store.CreateTemplate(ctx, tpl); err != nil {
		t.Fatal(err)
	}
	gotTpl, err := store.GetTemplate(ctx, "tpl_gate")
	if err != nil {
		t.Fatal(err)
	}
	if gotTpl.Steps[1].Approval == nil || !gotTpl.Steps[1].Approval.NoSelfApproval {
		t.Fatalf("expected NoSelfApproval=true, got %+v", gotTpl.Steps[1].Approval)
	}

	inst := &domain.WorkflowInstance{
		ID: "ins_1", TemplateID: "tpl_gate", TemplateVersion: 1, TeamID: "team_1", Name: "inst",
		IntegrationConfigs: []domain.IntegrationConfig{
			{ID: "ic_1", InstanceID: "ins_1", AdapterType: "combine", Config: json.RawMessage(`{"repo":"org/app"}`)},
		},
	}
	if err := store.CreateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	gotInst, err := store.GetInstance(ctx, "ins_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInst.IntegrationConfigs) != 1 || gotInst.IntegrationConfigs[0].AdapterType != "combine" {
		t.Fatalf("IntegrationConfigs = %+v", gotInst.IntegrationConfigs)
	}

	gotInst.IntegrationConfigs = []domain.IntegrationConfig{
		{ID: "ic_2", AdapterType: "github", Config: json.RawMessage(`{"repo":"org/pub"}`)},
	}
	if err := store.UpdateInstance(ctx, gotInst); err != nil {
		t.Fatal(err)
	}
	gotInst2, err := store.GetInstance(ctx, "ins_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(gotInst2.IntegrationConfigs) != 1 || gotInst2.IntegrationConfigs[0].AdapterType != "github" {
		t.Fatalf("updated IntegrationConfigs = %+v", gotInst2.IntegrationConfigs)
	}

	wi := &domain.WorkItem{ID: "wi_1", InstanceID: "ins_1", Title: "item", CurrentStepID: "stp_1"}
	if err := store.CreateWorkItem(ctx, wi); err != nil {
		t.Fatal(err)
	}

	link := &domain.ExternalLink{
		WorkItemID: "wi_1", ServiceType: "pull_request", Adapter: "github",
		ExternalID: "org/pub#42", URL: "https://github.com/org/pub/pull/42",
	}
	if err := store.UpsertExternalLink(ctx, link); err != nil {
		t.Fatal(err)
	}
	link.URL = "https://github.com/org/pub/pull/42?v=2"
	if err := store.UpsertExternalLink(ctx, link); err != nil {
		t.Fatal(err)
	}

	links, err := store.ListExternalLinks(ctx, "wi_1")
	if err != nil {
		t.Fatal(err)
	}
	if len(links) != 1 || links[0].URL != "https://github.com/org/pub/pull/42?v=2" {
		t.Fatalf("ListExternalLinks = %+v", links)
	}
	found, err := store.FindWorkItemByExternalLink(ctx, "github", "pull_request", "org/pub#42")
	if err != nil || found.ID != "wi_1" {
		t.Fatalf("FindWorkItemByExternalLink = (%+v, %v)", found, err)
	}
	byAdapter, err := store.ListExternalLinksByAdapter(ctx, "github", "pull_request")
	if err != nil || len(byAdapter) != 1 {
		t.Fatalf("ListExternalLinksByAdapter = (%+v, %v)", byAdapter, err)
	}
}
