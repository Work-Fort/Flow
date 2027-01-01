// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunItemLinks checks links between work items: both directions are saved
// and removed together, and blocking links never form a cycle.
func RunItemLinks(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_l", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_l", TemplateID: "tpl_l", Key: "k", Name: "S", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_l", TemplateID: "tpl_l", TemplateVersion: 1, TeamID: "t", Name: "l"}))
	for _, id := range []string{"wi_a", "wi_b", "wi_c", "wi_d"} {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_l", Title: id, CurrentStepID: "stp_l", Priority: domain.PriorityNormal}))
	}
	link := func(from, typ, to string) *domain.ExternalLink {
		return &domain.ExternalLink{WorkItemID: from, Adapter: domain.RuleLinkAdapter, ServiceType: typ, ExternalID: to}
	}
	check := func(what, id string, want ...string) {
		t.Helper()
		links, err := s.ListExternalLinks(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range links {
			got = append(got, l.ServiceType+" "+l.ExternalID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: links of %s = %v, want %v", what, id, got, want)
		}
	}

	must(t, s.LinkWorkItems(ctx, link("wi_a", domain.LinkTypeBlocks, "wi_b")))
	must(t, s.LinkWorkItems(ctx, link("wi_b", domain.LinkTypeBlockedBy, "wi_a"))) // the same link again
	check("linked", "wi_a", "blocks wi_b")
	check("linked", "wi_b", "blocked_by wi_a")

	// Nothing is written when either item is missing.
	for _, l := range []*domain.ExternalLink{link("wi_a", domain.LinkTypeBlocks, "wi_x"), link("wi_x", domain.LinkTypeBlocks, "wi_a")} {
		if err := s.LinkWorkItems(ctx, l); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("link with a missing item: %v", err)
		}
	}
	check("missing item", "wi_a", "blocks wi_b")

	// A cycle is refused from either side, also through a link stored in one
	// direction only, and the error names its items.
	must(t, s.UpsertExternalLink(ctx, link("wi_c", domain.LinkTypeBlockedBy, "wi_b")))
	for _, l := range []*domain.ExternalLink{link("wi_c", domain.LinkTypeBlocks, "wi_a"), link("wi_a", domain.LinkTypeBlockedBy, "wi_c")} {
		err := s.LinkWorkItems(ctx, l)
		if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "wi_a blocks wi_b blocks wi_c blocks wi_a") {
			t.Fatalf("cycle %s %s %s: %v", l.WorkItemID, l.ServiceType, l.ExternalID, err)
		}
	}
	if err := s.LinkWorkItems(ctx, link("wi_a", domain.LinkTypeBlocks, "wi_a")); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("self link: %v", err)
	}
	check("cycle refused", "wi_a", "blocks wi_b")
	check("cycle refused", "wi_c", "blocked_by wi_b")
	// Other links may go round, and more than one item may block another.
	must(t, s.LinkWorkItems(ctx, link("wi_c", "related", "wi_a")))
	must(t, s.LinkWorkItems(ctx, link("wi_a", domain.LinkTypeBlocks, "wi_c")))
	check("related", "wi_a", "blocks wi_b", "blocks wi_c", "related wi_c")
	g, err := s.GetBlockGraph(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(slices.Values(g.Blockers["wi_c"])); !slices.Equal(got, []string{"wi_a", "wi_b"}) {
		t.Fatalf("blockers of wi_c = %v", got)
	}

	// Removing takes both directions, or the only one stored, from either
	// side, and leaves the other links alone.
	must(t, s.DeleteExternalLink(ctx, link("wi_c", domain.LinkTypeBlockedBy, "wi_a")))
	check("removed", "wi_a", "blocks wi_b", "related wi_c")
	must(t, s.DeleteExternalLink(ctx, link("wi_b", domain.LinkTypeBlocks, "wi_c")))
	check("removed", "wi_c", "related wi_a")
	if err := s.DeleteExternalLink(ctx, link("wi_b", domain.LinkTypeBlocks, "wi_c")); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("remove a missing link: %v", err)
	}
	must(t, s.LinkWorkItems(ctx, link("wi_c", domain.LinkTypeBlocks, "wi_a"))) // no cycle any more
	pr := &domain.ExternalLink{WorkItemID: "wi_d", Adapter: "github", ServiceType: "pull_request", ExternalID: "org/pub#1"}
	must(t, s.UpsertExternalLink(ctx, pr))
	must(t, s.DeleteExternalLink(ctx, pr))
	check("forge link removed", "wi_d")

	// A required approval is a blocked_by link that keeps its mark, in both
	// directions, whatever plain link is saved over it later. The blocking item
	// needs a gate that can approve it.
	if err := s.LinkWorkItems(ctx, link("wi_d", domain.LinkTypeRequiredApproval, "wi_c")); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("required approval of an item without a gate: %v", err)
	}
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_lg", Name: "gated", Version: 1,
		Steps: []domain.Step{{ID: "stp_lg", TemplateID: "tpl_lg", Key: "k", Name: "G", Type: domain.StepTypeGate,
			Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_lg", TemplateID: "tpl_lg", TemplateVersion: 1, TeamID: "t", Name: "lg"}))
	must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_g", InstanceID: "ins_lg", Title: "g", CurrentStepID: "stp_lg", Priority: domain.PriorityNormal}))
	must(t, s.LinkWorkItems(ctx, link("wi_d", domain.LinkTypeRequiredApproval, "wi_g")))
	must(t, s.LinkWorkItems(ctx, link("wi_g", domain.LinkTypeBlocks, "wi_d")))
	check("required", "wi_d", "blocked_by wi_g")
	check("required", "wi_g", "blocks wi_d")
	for _, id := range []string{"wi_g", "wi_d"} {
		links, err := s.ListExternalLinks(ctx, id)
		must(t, err)
		if len(links) != 1 || !links[0].RequiredApproval {
			t.Fatalf("links of %s = %+v, want one required approval", id, links)
		}
	}
	g, err = s.GetBlockGraph(ctx)
	must(t, err)
	if len(g.Required) != 1 || !g.Required[[2]string{"wi_d", "wi_g"}] {
		t.Fatalf("required approvals = %v", g.Required)
	}
	must(t, s.DeleteExternalLink(ctx, link("wi_d", domain.LinkTypeBlockedBy, "wi_g")))
	check("required link removed", "wi_d")
	check("required link removed", "wi_g")

	// Of two concurrent links that close a cycle together, one is refused.
	errs := make(chan error, 2)
	for _, l := range []*domain.ExternalLink{link("wi_d", domain.LinkTypeBlocks, "wi_b"), link("wi_b", domain.LinkTypeBlocks, "wi_d")} {
		go func() { errs <- s.LinkWorkItems(ctx, l) }()
	}
	e1, e2 := <-errs, <-errs
	if (e1 == nil) == (e2 == nil) || !errors.Is(errors.Join(e1, e2), domain.ErrValidation) {
		t.Fatalf("concurrent links = %v, %v; want one refused", e1, e2)
	}
}

// RunItemDependencies checks the dependencies saved with a new item or a
// patch: all of the change is saved or none of it.
func RunItemDependencies(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_l", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_l", TemplateID: "tpl_l", Key: "k", Name: "S", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_l", TemplateID: "tpl_l", TemplateVersion: 1, TeamID: "t", Name: "l"}))
	create := func(id string, dependsOn ...string) error {
		return s.CreatePlacedWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_l", Title: id, CurrentStepID: "stp_l"},
			&domain.WorkItemPlacement{DependsOn: dependsOn})
	}
	check := func(what, id string, want ...string) {
		t.Helper()
		g, err := s.GetBlockGraph(ctx)
		must(t, err)
		got := slices.Sorted(slices.Values(g.Blockers[id]))
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %s depends on %v, want %v", what, id, got, want)
		}
	}
	must(t, create("wi_a"))
	must(t, create("wi_b"))
	must(t, create("wi_c", "wi_a", "wi_b"))
	check("created", "wi_c", "wi_a", "wi_b")
	if err := create("wi_d", "wi_a", "wi_x"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("create with a missing dependency: %v", err)
	}
	if _, err := s.GetWorkItem(ctx, "wi_d"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("the refused item was created: %v", err)
	}

	title := "changed"
	for name, tc := range map[string]struct {
		id    string
		patch domain.WorkItemPatch
	}{
		"missing":   {"wi_c", domain.WorkItemPatch{DependsOn: []string{"wi_x"}}},
		"itself":    {"wi_c", domain.WorkItemPatch{DependsOn: []string{"wi_c"}}},
		"cycle":     {"wi_a", domain.WorkItemPatch{DependsOn: []string{"wi_c"}}},
		"both":      {"wi_c", domain.WorkItemPatch{DependsOn: []string{"wi_a"}, RemoveDependsOn: []string{"wi_a"}}},
		"not there": {"wi_c", domain.WorkItemPatch{RemoveDependsOn: []string{"wi_a", "wi_x"}}},
	} {
		tc.patch.Title = &title
		if _, err := s.PatchWorkItem(ctx, tc.id, &tc.patch); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
		if w, err := s.GetWorkItem(ctx, tc.id); err != nil || w.Title != tc.id {
			t.Errorf("%s: title %q, %v", name, w.Title, err)
		}
	}
	check("refused", "wi_c", "wi_a", "wi_b")
	check("refused", "wi_a")

	// A dependency can be turned around once it is removed.
	_, err := s.PatchWorkItem(ctx, "wi_c", &domain.WorkItemPatch{RemoveDependsOn: []string{"wi_a"}})
	must(t, err)
	w, err := s.PatchWorkItem(ctx, "wi_a", &domain.WorkItemPatch{DependsOn: []string{"wi_c"}})
	must(t, err)
	if len(w.ExternalLinks) != 1 || w.ExternalLinks[0].ExternalID != "wi_c" {
		t.Errorf("patched item has the links %+v", w.ExternalLinks)
	}
	check("turned", "wi_c", "wi_b")

	// Patches that would close a cycle together can't both be saved.
	must(t, create("wi_e"))
	must(t, create("wi_f"))
	errs := make(chan error, 2)
	for _, p := range [][2]string{{"wi_e", "wi_f"}, {"wi_f", "wi_e"}} {
		go func() {
			_, err := s.PatchWorkItem(ctx, p[0], &domain.WorkItemPatch{DependsOn: []string{p[1]}})
			errs <- err
		}()
	}
	if a, b := <-errs, <-errs; (a == nil) == (b == nil) {
		t.Errorf("concurrent opposite dependencies: %v, %v", a, b)
	}
}
