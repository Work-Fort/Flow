// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func TestMergePR_SquashTitle(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		method, title string
		tags          []string
		want          string // empty: refused
	}{
		"type tag":                   {"squash", "Retry uploads", []string{"fix", "acp"}, "fix: retry uploads (#5)"},
		"acronym stays":              {"squash", "API keys expire", []string{"feat"}, "feat: API keys expire (#5)"},
		"tag replaces title prefix":  {"squash", "fix(acp): Retry", []string{"feat"}, "feat: retry (#5)"},
		"never a breaking change":    {"squash", "feat!: drop v1", []string{"feat"}, "feat: drop v1 (#5)"},
		"title in commit form":       {"squash", "fix(acp): Retry", []string{"acp"}, "fix(acp): Retry (#5)"},
		"two types, title has one":   {"squash", "docs: explain", []string{"feat", "fix"}, "docs: explain (#5)"},
		"no type":                    {"squash", "Retry uploads", []string{"acp"}, ""},
		"two types":                  {"squash", "Retry uploads", []string{"feat", "fix"}, ""},
		"breaking title, no type":    {"squash", "feat!: drop v1", nil, ""},
		"merge keeps the PR title":   {"merge", "Retry uploads", []string{"fix"}, "Retry uploads (#5)"},
		"rebase keeps the PR title":  {"rebase", "Retry uploads", nil, "Retry uploads (#5)"},
		"default keeps the PR title": {"", "Retry uploads", []string{"fix"}, "Retry uploads (#5)"},
	} {
		t.Run(name, func(t *testing.T) {
			store, svc, forge := newPRFixture(t, `{"combine_branch":"feat/x"}`)
			setPRFields(t, store, map[string]string{"pr_title": tc.title, "merge_method": tc.method})
			if _, err := store.PatchWorkItem(ctx, "wi_pr", &domain.WorkItemPatch{Tags: &tc.tags}); err != nil {
				t.Fatal(err)
			}
			openPR(t, store, svc)
			if forge.pr.Title != tc.title {
				t.Errorf("PR title = %q, want it plain: %q", forge.pr.Title, tc.title)
			}
			approved := forge.pr.HeadSHA
			if _, err := store.PatchWorkItem(ctx, "wi_pr", &domain.WorkItemPatch{ApprovedCommit: &approved}); err != nil {
				t.Fatal(err)
			}
			_, err := svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_pr", TransitionID: "trn_df_merge"})
			if tc.want == "" {
				if !errors.Is(err, domain.ErrNeedsTypeTag) || !strings.Contains(err.Error(), "squash merge needs one type tag on the item") {
					t.Errorf("err = %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if forge.mergeTitle != tc.want {
				t.Errorf("merge commit title = %q, want %q", forge.mergeTitle, tc.want)
			}
		})
	}
}

func TestHandIn_SquashNeedsTypeTag(t *testing.T) {
	ctx := context.Background()
	f := newWorkCheckFixture(t, workCheckRuntime, `{"combine_branch":"feat/x","merge_method":"squash"}`)
	f.combine.res = domain.BranchComparison{BranchExists: true, BaseExists: true, HasNewCommits: true}
	err := f.handIn(TransitionRequest{ActorAgentID: "flow-dev"})
	if !errors.Is(err, domain.ErrNeedsTypeTag) || !strings.Contains(err.Error(), "flow items update wi_wk --tag") {
		t.Fatalf("err = %v", err)
	}
	f.assertNotMoved(t)
	if _, err := f.store.PatchWorkItem(ctx, "wi_wk", &domain.WorkItemPatch{AddTags: []string{"fix"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.handIn(TransitionRequest{ActorAgentID: "flow-dev"}); err != nil {
		t.Fatalf("with a type tag: %v", err)
	}
}

func TestEditWorkItem_Audit(t *testing.T) {
	ctx := context.Background()
	store, svc, _ := newPRFixture(t, `{}`)
	secret := "not in the log"
	patch := &domain.WorkItemPatch{
		Description: &secret, AddTags: []string{"docs", "ga"},
		FieldsPatch: map[string]json.RawMessage{"note": json.RawMessage(`"` + secret + `"`)},
	}
	for range 2 { // the second changes nothing
		if _, err := svc.EditWorkItem(ctx, "wi_pr", patch, "lead"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.EditWorkItem(ctx, "wi_pr", &domain.WorkItemPatch{RemoveTags: []string{"ga"}}, "lead"); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"work_item_id": "wi_pr", "changed": []any{"description", "fields", "tags"}, "fields": []any{"note"},
			"tags": []any{"docs", "ga"}, "tags_added": []any{"docs", "ga"}, "tags_removed": []any{}},
		{"work_item_id": "wi_pr", "changed": []any{"tags"}, "tags": []any{"docs"}, "tags_added": []any{}, "tags_removed": []any{"ga"}},
	}
	// prAudits also checks that the actor is lead.
	if got := prAudits(t, store, domain.AuditEventWorkItemUpdated); !reflect.DeepEqual(got, want) {
		t.Errorf("audited %v, want %v", got, want)
	}
}
