// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunBlockingPairs runs the ListBlockingPairs contract tests against the
// store returned by open.
func RunBlockingPairs(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_bp", Name: "bp", Version: 1, Steps: []domain.Step{
		{ID: "stp_bp_a", TemplateID: "tpl_bp", Key: "a", Name: "A", Type: domain.StepTypeTask},
		{ID: "stp_bp_b", TemplateID: "tpl_bp", Key: "b", Name: "B", Type: domain.StepTypeTask, Position: 1},
	}}))
	for _, id := range []string{"ins_bp1", "ins_bp2"} {
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_bp", TemplateVersion: 1, TeamID: "t", Name: id}))
	}
	base := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	// IDs run against the creation order, which decides.
	for i, w := range []struct{ id, instance, step string }{
		{"wi_z", "ins_bp1", "stp_bp_a"},
		{"wi_y", "ins_bp1", "stp_bp_b"},
		{"wi_x", "ins_bp1", "stp_bp_a"},
		{"wi_other", "ins_bp2", "stp_bp_b"},
	} {
		at := base.Add(time.Duration(i) * time.Hour)
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: w.id, InstanceID: w.instance, Title: "title " + w.id, CurrentStepID: w.step,
			Priority: domain.PriorityNormal, CreatedAt: at, UpdatedAt: at}))
	}
	link := func(from, typ, to string) *domain.ExternalLink {
		return &domain.ExternalLink{WorkItemID: from, Adapter: domain.RuleLinkAdapter, ServiceType: typ, ExternalID: to}
	}
	must(t, s.LinkWorkItems(ctx, link("wi_z", domain.LinkTypeBlocks, "wi_x")))             // both directions
	must(t, s.UpsertExternalLink(ctx, link("wi_x", domain.LinkTypeBlockedBy, "wi_other"))) // one direction each
	must(t, s.UpsertExternalLink(ctx, link("wi_other", domain.LinkTypeBlocks, "wi_y")))
	must(t, s.LinkWorkItems(ctx, link("wi_z", "related", "wi_y")))
	must(t, s.UpsertExternalLink(ctx, link("wi_z", domain.LinkTypeBlockedBy, "wi_missing")))
	must(t, s.UpsertExternalLink(ctx, &domain.ExternalLink{WorkItemID: "wi_z", Adapter: "github", ServiceType: domain.LinkTypeBlockedBy, ExternalID: "wi_y"}))

	for instance, want := range map[string][]domain.BlockingPair{
		"ins_bp1": {
			{BlockedID: "wi_y", BlockedTitle: "title wi_y", BlockedStepID: "stp_bp_b",
				BlockerID: "wi_other", BlockerTitle: "title wi_other", BlockerStepID: "stp_bp_b", BlockerInstanceID: "ins_bp2"},
			{BlockedID: "wi_x", BlockedTitle: "title wi_x", BlockedStepID: "stp_bp_a",
				BlockerID: "wi_z", BlockerTitle: "title wi_z", BlockerStepID: "stp_bp_a", BlockerInstanceID: "ins_bp1"},
			{BlockedID: "wi_x", BlockedTitle: "title wi_x", BlockedStepID: "stp_bp_a",
				BlockerID: "wi_other", BlockerTitle: "title wi_other", BlockerStepID: "stp_bp_b", BlockerInstanceID: "ins_bp2"},
		},
		"ins_bp2": nil,
	} {
		got, err := s.ListBlockingPairs(ctx, instance)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %+v, want %+v", instance, got, want)
		}
	}
}
