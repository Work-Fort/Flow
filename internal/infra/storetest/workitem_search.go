// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkItemSearch runs the SearchWorkItems contract tests against the store
// returned by open (a fresh, empty store per call).
func RunWorkItemSearch(t *testing.T, open func(t *testing.T) domain.Store) {
	s := open(t)
	seedSearch(t, s)
	all := []string{"ins_s1", "ins_s2"}

	for _, tc := range []struct {
		name      string
		instances []string
		query     string
		limit     int
		want      []string
	}{
		{"EmptyQueryRecency", all, "", 50,
			[]string{"wi_tie_a", "wi_tie_b", "wi_abc", "wi_ab", "wi_other", "wi_pct", "wi_under", "wi_slash", "wi_titleab", "wi_bait"}},
		{"WhitespaceQueryIsEmpty", all, "  ", 2, []string{"wi_tie_a", "wi_tie_b"}},
		{"ExactIDFirst", all, "wi_ab", 50, []string{"wi_ab", "wi_abc"}},
		{"ExactIDWithoutPrefix", all, "AB", 50, []string{"wi_ab", "wi_abc", "wi_titleab"}},
		{"BarePrefix", all, "ab", 1, []string{"wi_ab"}},
		{"IDPrefixUppercase", all, "WI_A", 50, []string{"wi_abc", "wi_ab"}},
		{"TitleCaseInsensitive", all, "gadget", 50, []string{"wi_abc", "wi_other"}},
		{"EscapePercent", all, "100%", 50, []string{"wi_pct"}},
		{"EscapeUnderscore", all, "a_b", 50, []string{"wi_under"}},
		{"EscapeBackslash", all, `c:\x`, 50, []string{"wi_slash"}},
		{"TieBreak", all, "tie", 50, []string{"wi_tie_a", "wi_tie_b"}},
		{"Limit", all, "", 3, []string{"wi_tie_a", "wi_tie_b", "wi_abc"}},
		{"InstanceScope", []string{"ins_s2"}, "", 50, []string{"wi_other", "wi_pct"}},
		{"InstanceScopeWithQuery", []string{"ins_s2"}, "ab", 50, []string{}},
		{"NoInstances", nil, "", 50, []string{}},
		{"ZeroLimit", all, "", 0, []string{}},
		{"NoMatch", all, "zzz", 50, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.SearchWorkItems(context.Background(), domain.WorkItemSearchFilter{
				InstanceIDs: tc.instances, Query: tc.query, Limit: tc.limit,
			})
			if err != nil {
				t.Fatal(err)
			}
			if got == nil {
				t.Fatal("got nil slice, want empty")
			}
			ids := make([]string, 0, len(got))
			for _, w := range got {
				ids = append(ids, w.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("got %v, want %v", ids, tc.want)
			}
		})
	}

	t.Run("ReturnsFullItems", func(t *testing.T) {
		got, err := s.SearchWorkItems(context.Background(), domain.WorkItemSearchFilter{
			InstanceIDs: all, Query: "wi_abc", Limit: 1,
		})
		if err != nil || len(got) != 1 {
			t.Fatalf("got %v, %v", got, err)
		}
		w := got[0]
		if w.InstanceID != "ins_s1" || w.Title != "Gadget widget" || w.CurrentStepID != "tpl_srch_s1" ||
			w.Priority != domain.PriorityHigh || w.UpdatedAt.IsZero() {
			t.Errorf("item = %+v", w)
		}
	})

	// Last: open may reset a shared database (Postgres).
	t.Run("Facets", func(t *testing.T) {
		runFacetSearch(t, open(t))
	})
}

func seedSearch(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := context.Background()
	seedTemplate(t, s, "tpl_srch", nil)
	for _, id := range []string{"ins_s1", "ins_s2", "ins_s3"} {
		if err := s.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: id, TemplateID: "tpl_srch", TemplateVersion: 1, TeamID: "team", Name: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, w := range []struct {
		id, instance, title string
		age                 int // hours before the newest
	}{
		{"wi_tie_b", "ins_s1", "Tie", 0},
		{"wi_tie_a", "ins_s1", "Tie", 0},
		{"wi_abc", "ins_s1", "Gadget widget", 1},
		{"wi_ab", "ins_s1", "Plain", 2},
		{"wi_other", "ins_s2", "Another GADGET", 3},
		{"wi_pct", "ins_s2", "Done 100% now", 4},
		{"wi_under", "ins_s1", "a_b literal", 5},
		{"wi_slash", "ins_s1", `path c:\x here`, 6},
		{"wi_titleab", "ins_s1", "Mentions AB in title", 7},
		// Out of scope for every case: matches everything but lives in ins_s3.
		{"wi_ab_hidden", "ins_s3", "ab gadget tie 100% a_b c:\\x", -1},
		// Wildcard bait: would match "100%", "a_b" or `c:\x` if not escaped.
		{"wi_bait", "ins_s1", "Done 1000 now aXb c:x", 8},
	} {
		at := base.Add(-time.Duration(w.age) * time.Hour)
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{
			ID: w.id, InstanceID: w.instance, Title: w.title, CurrentStepID: "tpl_srch_s1",
			Priority: domain.PriorityHigh, CreatedAt: at, UpdatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// runFacetSearch runs the filter, sort, offset and count contract tests.
func runFacetSearch(t *testing.T, s domain.Store) {
	ctx := context.Background()
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl_fac", Name: "tpl fac", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_fac_a", TemplateID: "tpl_fac", Key: "a", Name: "A", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_fac_b", TemplateID: "tpl_fac", Key: "b", Name: "B", Type: domain.StepTypeGate, Position: 1},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{
		ID: "ins_fac", TemplateID: "tpl_fac", TemplateVersion: 1, TeamID: "team", Name: "fac",
	}); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i, w := range []struct {
		id, assignee, step, desc, fields string
		priority                         domain.Priority
	}{
		// Newest first by updated_at; created_at runs the other way.
		{"wi_f1", "alice", "stp_fac_a", "", `{"due_at":"2026-03-02T00:00:00Z"}`, domain.PriorityLow},
		{"wi_f2", "", "stp_fac_b", "needle in description", `{}`, domain.PriorityCritical},
		{"wi_f3", "bob", "stp_fac_a", "", `{"due_at":"2026-03-01T00:00:00Z"}`, domain.PriorityHigh},
		{"wi_f4", "alice", "stp_fac_b", "", `{"due_at":""}`, domain.PriorityNormal},
	} {
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{
			ID: w.id, InstanceID: "ins_fac", Title: "facet " + w.id, Description: w.desc,
			CurrentStepID: w.step, AssignedAgentID: w.assignee, Priority: w.priority, Fields: json.RawMessage(w.fields),
			CreatedAt: base.Add(time.Duration(i) * time.Hour), UpdatedAt: base.Add(-time.Duration(i) * time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}
	inst := []string{"ins_fac"}
	for _, tc := range []struct {
		name string
		f    domain.WorkItemSearchFilter
		want []string
	}{
		{"Assignee", domain.WorkItemSearchFilter{AssigneeIDs: []string{"alice"}}, []string{"wi_f1", "wi_f4"}},
		{"AssigneeMany", domain.WorkItemSearchFilter{AssigneeIDs: []string{"alice", "bob"}}, []string{"wi_f1", "wi_f3", "wi_f4"}},
		{"Unassigned", domain.WorkItemSearchFilter{Unassigned: true}, []string{"wi_f2"}},
		{"AssigneeOrUnassigned", domain.WorkItemSearchFilter{AssigneeIDs: []string{"bob"}, Unassigned: true}, []string{"wi_f2", "wi_f3"}},
		{"Priority", domain.WorkItemSearchFilter{Priorities: []string{"critical", "low"}}, []string{"wi_f1", "wi_f2"}},
		{"Steps", domain.WorkItemSearchFilter{FilterSteps: true, StepIDs: []string{"stp_fac_b"}}, []string{"wi_f2", "wi_f4"}},
		{"NoSteps", domain.WorkItemSearchFilter{FilterSteps: true}, []string{}},
		{"ActionAssigneeOrStep", domain.WorkItemSearchFilter{FilterAction: true, ActionAssigneeIDs: []string{"bob"}, ActionStepIDs: []string{"stp_fac_b"}}, []string{"wi_f2", "wi_f3", "wi_f4"}},
		{"ActionNothing", domain.WorkItemSearchFilter{FilterAction: true}, []string{}},
		{"Combined", domain.WorkItemSearchFilter{AssigneeIDs: []string{"alice"}, FilterSteps: true, StepIDs: []string{"stp_fac_a"}}, []string{"wi_f1"}},
		{"SortPriority", domain.WorkItemSearchFilter{Sort: domain.SortPriorityDesc}, []string{"wi_f2", "wi_f3", "wi_f4", "wi_f1"}},
		{"SortCreated", domain.WorkItemSearchFilter{Sort: domain.SortCreatedDesc}, []string{"wi_f4", "wi_f3", "wi_f2", "wi_f1"}},
		{"SortDue", domain.WorkItemSearchFilter{Sort: domain.SortDueAsc}, []string{"wi_f3", "wi_f1", "wi_f2", "wi_f4"}},
		{"Offset", domain.WorkItemSearchFilter{Offset: 1, Limit: 2}, []string{"wi_f2", "wi_f3"}},
		{"Unlimited", domain.WorkItemSearchFilter{Unlimited: true, Limit: 0, Offset: 3}, []string{"wi_f1", "wi_f2", "wi_f3", "wi_f4"}},
		{"Description", domain.WorkItemSearchFilter{Query: "NEEDLE"}, []string{"wi_f2"}},
		{"QueryWithSort", domain.WorkItemSearchFilter{Query: "facet", Sort: domain.SortPriorityDesc}, []string{"wi_f2", "wi_f3", "wi_f4", "wi_f1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.f
			f.InstanceIDs = inst
			if f.Limit == 0 && !f.Unlimited {
				f.Limit = 50
			}
			got, err := s.SearchWorkItems(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]string, 0, len(got))
			for _, w := range got {
				ids = append(ids, w.ID)
			}
			if !slices.Equal(ids, tc.want) {
				t.Errorf("got %v, want %v", ids, tc.want)
			}
			n, err := s.CountWorkItems(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			wantCount := len(tc.want)
			if tc.name == "Offset" {
				wantCount = 4
			}
			if n != wantCount {
				t.Errorf("count = %d, want %d", n, wantCount)
			}
		})
	}
	t.Run("CountNoInstances", func(t *testing.T) {
		if n, err := s.CountWorkItems(ctx, domain.WorkItemSearchFilter{}); err != nil || n != 0 {
			t.Errorf("count = %d, %v", n, err)
		}
	})
}
