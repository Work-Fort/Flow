// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// testTags covers how work item tags are stored, filtered and counted.
func testTags(t *testing.T, s domain.Store) {
	ctx := context.Background()
	seedTemplate(t, s, "tpl_t", nil)
	for _, id := range []string{"ins_t", "ins_o"} {
		must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: id, TemplateID: "tpl_t", TemplateVersion: 1, TeamID: "team", Name: id}))
	}
	create := func(id, inst string, tags ...string) error {
		return s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: inst, Title: id, CurrentStepID: "tpl_t_s1", Tags: tags})
	}
	must(t, create("wi_t1", "ins_t", "GA", "docs", "ga"))
	must(t, create("wi_t2", "ins_t", "docs"))
	must(t, create("wi_t3", "ins_t"))
	must(t, create("wi_t4", "ins_t", "docs-site"))
	must(t, create("wi_o1", "ins_o", "docs"))
	if err := create("wi_bad", "ins_t", "a b"); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("bad tag: %v", err)
	}

	// Every read returns them.
	wantTags := func(where string, w *domain.WorkItem, want ...string) {
		t.Helper()
		if !slices.Equal(w.Tags, want) {
			t.Errorf("%s: %s has tags %v, want %v", where, w.ID, w.Tags, want)
		}
	}
	w, err := s.GetWorkItem(ctx, "wi_t1")
	must(t, err)
	wantTags("get", w, "docs", "ga")
	all, err := s.ListWorkItems(ctx, "ins_t", "", "", "")
	must(t, err)
	for _, w := range all {
		if w.ID == "wi_t1" {
			wantTags("list", w, "docs", "ga")
		}
	}

	// Filters: all of the tags, and whole tags only.
	for _, tc := range []struct{ tags, want []string }{
		{nil, []string{"wi_t1", "wi_t2", "wi_t3", "wi_t4"}},
		{[]string{"docs"}, []string{"wi_t1", "wi_t2"}},
		{[]string{"docs", "ga"}, []string{"wi_t1"}},
		{[]string{"site"}, nil},
	} {
		ids := func(items []*domain.WorkItem, err error) []string {
			must(t, err)
			var out []string
			for _, w := range items {
				out = append(out, w.ID)
			}
			slices.Sort(out)
			return out
		}
		if got := ids(s.ListWorkItemsStacked(ctx, domain.WorkItemFilter{InstanceID: "ins_t", Tags: tc.tags})); !slices.Equal(got, tc.want) {
			t.Errorf("list by %v = %v, want %v", tc.tags, got, tc.want)
		}
		f := domain.WorkItemSearchFilter{InstanceIDs: []string{"ins_t"}, Tags: tc.tags, Query: "wi_t", Limit: 10}
		if got := ids(s.SearchWorkItems(ctx, f)); !slices.Equal(got, tc.want) {
			t.Errorf("search by %v = %v, want %v", tc.tags, got, tc.want)
		}
		if n, err := s.CountWorkItems(ctx, f); err != nil || n != len(tc.want) {
			t.Errorf("count by %v = %d, %v", tc.tags, n, err)
		}
	}

	// A patch changes them; a writer with a stale item doesn't.
	stale := w
	w, err = s.PatchWorkItem(ctx, "wi_t1", &domain.WorkItemPatch{AddTags: []string{"Bug"}, RemoveTags: []string{"ga"}})
	must(t, err)
	wantTags("patch", w, "bug", "docs")
	must(t, s.UpdateWorkItem(ctx, stale))
	w, err = s.GetWorkItem(ctx, "wi_t1")
	must(t, err)
	wantTags("after a stale update", w, "bug", "docs")

	counts, err := s.CountTags(ctx, "ins_t")
	must(t, err)
	if want := []domain.TagCount{{Tag: "docs", Count: 2}, {Tag: "bug", Count: 1}, {Tag: "docs-site", Count: 1}}; !slices.Equal(counts, want) {
		t.Errorf("counts = %v, want %v", counts, want)
	}
	w, err = s.PatchWorkItem(ctx, "wi_t1", &domain.WorkItemPatch{Tags: &[]string{}})
	must(t, err)
	wantTags("cleared", w)
}
