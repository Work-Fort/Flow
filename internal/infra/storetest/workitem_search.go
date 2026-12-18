// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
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
