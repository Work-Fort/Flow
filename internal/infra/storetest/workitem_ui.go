// SPDX-License-Identifier: Apache-2.0

// Package storetest holds backend-agnostic store contract tests run by
// both the SQLite and Postgres store test suites.
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkItemPatchAndUIConfig runs the PatchWorkItem and ui_config
// contract tests against the store returned by open (a fresh, empty
// store per call).
func RunWorkItemPatchAndUIConfig(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("TemplateUIConfigRoundTrip", func(t *testing.T) { testTemplateUIConfig(t, open(t)) })
	t.Run("InstanceUIConfigRoundTrip", func(t *testing.T) { testInstanceUIConfig(t, open(t)) })
	t.Run("PatchWorkItem", func(t *testing.T) { testPatchWorkItem(t, open(t)) })
	t.Run("PatchWorkItemStale", func(t *testing.T) { testPatchWorkItemStale(t, open(t)) })
	t.Run("ApprovedCommit", func(t *testing.T) { testApprovedCommit(t, open(t)) })
	t.Run("SentBackCommit", func(t *testing.T) { testSentBackCommit(t, open(t)) })
	t.Run("PRRework", func(t *testing.T) { testPRRework(t, open(t)) })
	t.Run("PRMerger", func(t *testing.T) { testPRMerger(t, open(t)) })
	t.Run("Tags", func(t *testing.T) { testTags(t, open(t)) })
	t.Run("CreateOnce", func(t *testing.T) { testCreateOnce(t, open(t)) })
}

func jsonEqual(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	if want == "" {
		if got != nil {
			t.Fatalf("got %s, want nil", got)
		}
		return
	}
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("unmarshal got %q: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("unmarshal want: %v", err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("got %s, want %s", gb, wb)
	}
}

func seedTemplate(t *testing.T, s domain.Store, id string, uiCfg json.RawMessage) {
	t.Helper()
	err := s.CreateTemplate(context.Background(), &domain.WorkflowTemplate{
		ID: id, Name: "tpl " + id, Version: 1, UIConfig: uiCfg,
		Steps: []domain.Step{{ID: id + "_s1", TemplateID: id, Key: "todo", Name: "Todo", Type: domain.StepTypeTask, Position: 0}},
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}
}

func testTemplateUIConfig(t *testing.T, s domain.Store) {
	ctx := context.Background()
	seedTemplate(t, s, "tpl_ui1", json.RawMessage(`{"views":[{"id":"board"}]}`))
	seedTemplate(t, s, "tpl_ui2", nil)

	got, err := s.GetTemplate(ctx, "tpl_ui1")
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, got.UIConfig, `{"views":[{"id":"board"}]}`)

	list, err := s.ListTemplates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]json.RawMessage{}
	for _, tpl := range list {
		found[tpl.ID] = tpl.UIConfig
	}
	jsonEqual(t, found["tpl_ui1"], `{"views":[{"id":"board"}]}`)
	jsonEqual(t, found["tpl_ui2"], "")

	got.UIConfig = json.RawMessage(`{"x":1}`)
	if err := s.UpdateTemplate(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTemplate(ctx, "tpl_ui1")
	jsonEqual(t, got.UIConfig, `{"x":1}`)
	if len(got.Steps) != 1 {
		t.Fatalf("steps lost on update: %+v", got.Steps)
	}

	got.UIConfig = nil
	if err := s.UpdateTemplate(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetTemplate(ctx, "tpl_ui1")
	jsonEqual(t, got.UIConfig, "")
}

func testInstanceUIConfig(t *testing.T, s domain.Store) {
	ctx := context.Background()
	seedTemplate(t, s, "tpl_i", nil)
	for _, inst := range []*domain.WorkflowInstance{
		{ID: "ins_ui1", TemplateID: "tpl_i", TemplateVersion: 1, TeamID: "team", Name: "one", UIConfig: json.RawMessage(`{"layout":"kanban"}`)},
		{ID: "ins_ui2", TemplateID: "tpl_i", TemplateVersion: 1, TeamID: "team", Name: "two"},
	} {
		if err := s.CreateInstance(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.GetInstance(ctx, "ins_ui1")
	if err != nil {
		t.Fatal(err)
	}
	jsonEqual(t, got.UIConfig, `{"layout":"kanban"}`)

	list, err := s.ListInstances(ctx, "team")
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]json.RawMessage{}
	for _, i := range list {
		found[i.ID] = i.UIConfig
	}
	jsonEqual(t, found["ins_ui1"], `{"layout":"kanban"}`)
	jsonEqual(t, found["ins_ui2"], "")

	got.UIConfig = json.RawMessage(`{"layout":"table"}`)
	got.IntegrationConfigs = nil
	if err := s.UpdateInstance(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetInstance(ctx, "ins_ui1")
	jsonEqual(t, got.UIConfig, `{"layout":"table"}`)

	got.UIConfig = nil
	if err := s.UpdateInstance(ctx, got); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetInstance(ctx, "ins_ui1")
	jsonEqual(t, got.UIConfig, "")
}

func seedWorkItem(t *testing.T, s domain.Store) *domain.WorkItem {
	t.Helper()
	ctx := context.Background()
	seedTemplate(t, s, "tpl_w", nil)
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_w", TemplateID: "tpl_w", TemplateVersion: 1, TeamID: "team", Name: "w"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateWorkItem(ctx, &domain.WorkItem{
		ID: "wi_w", InstanceID: "ins_w", Title: "Title", Description: "Desc",
		CurrentStepID: "tpl_w_s1", Priority: domain.PriorityNormal,
		Fields: json.RawMessage(`{"combine_branch":"feat/x","a":1,"b":2}`),
	}); err != nil {
		t.Fatal(err)
	}
	w, err := s.GetWorkItem(ctx, "wi_w")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func ptr[T any](v T) *T { return &v }

func testPatchWorkItem(t *testing.T, s domain.Store) {
	ctx := context.Background()
	orig := seedWorkItem(t, s)

	got, err := s.PatchWorkItem(ctx, orig.ID, &domain.WorkItemPatch{
		Priority:          ptr(domain.PriorityHigh),
		Description:       ptr(""),
		FieldsPatch:       map[string]json.RawMessage{"a": json.RawMessage(`null`), "c": json.RawMessage(`"new"`)},
		ExpectedUpdatedAt: ptr(orig.UpdatedAt),
	})
	if err != nil {
		t.Fatalf("PatchWorkItem: %v", err)
	}
	if got.Priority != domain.PriorityHigh || got.Description != "" || got.Title != "Title" {
		t.Fatalf("patched item = %+v", got)
	}
	jsonEqual(t, got.Fields, `{"combine_branch":"feat/x","b":2,"c":"new"}`)
	if !got.UpdatedAt.After(orig.UpdatedAt) {
		t.Fatalf("updated_at not advanced: %v -> %v", orig.UpdatedAt, got.UpdatedAt)
	}

	// The returned updated_at must round-trip as the next expected value,
	// including through RFC3339Nano text (what REST clients echo back).
	parsed, err := time.Parse(time.RFC3339Nano, got.UpdatedAt.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	got2, err := s.PatchWorkItem(ctx, orig.ID, &domain.WorkItemPatch{
		Title:             ptr("New title"),
		Fields:            json.RawMessage(`{"only":true}`),
		ExpectedUpdatedAt: &parsed,
	})
	if err != nil {
		t.Fatalf("second PatchWorkItem: %v", err)
	}
	if got2.Title != "New title" {
		t.Fatalf("title = %q", got2.Title)
	}
	jsonEqual(t, got2.Fields, `{"only":true}`)

	if _, err := s.PatchWorkItem(ctx, "wi_missing", &domain.WorkItemPatch{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing item err = %v", err)
	}
	if _, err := s.PatchWorkItem(ctx, orig.ID, &domain.WorkItemPatch{Title: ptr("  ")}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("blank title err = %v", err)
	}
}

// testApprovedCommit checks that only WorkItemPatch.ApprovedCommit changes the
// approved commit, and that every read returns it.
func testApprovedCommit(t *testing.T, s domain.Store) {
	ctx := context.Background()
	stale := seedWorkItem(t, s)
	if stale.ApprovedCommit != "" {
		t.Fatalf("new item has approved commit %q", stale.ApprovedCommit)
	}
	if _, err := s.PatchWorkItem(ctx, stale.ID, &domain.WorkItemPatch{ApprovedCommit: ptr("abc")}); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		got, err := s.GetWorkItem(ctx, stale.ID)
		if err != nil {
			t.Fatal(err)
		}
		list, err := s.ListWorkItems(ctx, "ins_w", "", "", "")
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %v, %v", list, err)
		}
		if got.ApprovedCommit != "abc" || list[0].ApprovedCommit != "abc" {
			t.Fatalf("%s: approved commit = %q, listed %q", when, got.ApprovedCommit, list[0].ApprovedCommit)
		}
	}
	check("after approval")
	for name, p := range map[string]*domain.WorkItemPatch{
		"fields":       {Fields: json.RawMessage(`{"approved_commit":"evil","published_commit":"evil"}`)},
		"fields_patch": {FieldsPatch: map[string]json.RawMessage{"approved_commit": json.RawMessage(`null`), "published_commit": json.RawMessage(`"evil"`)}},
		"empty fields": {Fields: json.RawMessage(`{}`)},
	} {
		if _, err := s.PatchWorkItem(ctx, stale.ID, p); err != nil {
			t.Fatal(err)
		}
		check(name)
	}
	// A writer holding an item from before the approval.
	stale.AssignedAgentID = "agent"
	if err := s.UpdateWorkItem(ctx, stale); err != nil {
		t.Fatal(err)
	}
	check("stale update")
	byAgent, err := s.ListWorkItemsByAgent(ctx, "agent")
	if err != nil || len(byAgent) != 1 || byAgent[0].ApprovedCommit != "abc" {
		t.Fatalf("by agent = %+v, %v", byAgent, err)
	}
	if _, err := s.ListWorkItemsByProject(ctx, "none"); err != nil {
		t.Fatal(err)
	}
}

// testSentBackCommit checks that the newest commit wins, that item writes leave
// it alone, and that items start without one.
func testSentBackCommit(t *testing.T, s domain.Store) {
	ctx := context.Background()
	item := seedWorkItem(t, s)
	none := func(when string) {
		t.Helper()
		if c, err := s.GetSentBackCommit(ctx, item.ID); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("%s: got %+v, %v, want ErrNotFound", when, c, err)
		}
	}
	none("new item")
	if err := s.DeleteSentBackCommit(ctx, item.ID); err != nil {
		t.Fatalf("delete without a record: %v", err)
	}
	want := domain.SentBackCommit{WorkItemID: item.ID, Repo: "app", Branch: "feat/y", Commit: "bbb"}
	for _, c := range []domain.SentBackCommit{{WorkItemID: item.ID, Repo: "old", Branch: "feat/x", Commit: "aaa"}, want} {
		if err := s.SetSentBackCommit(ctx, &c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.PatchWorkItem(ctx, item.ID, &domain.WorkItemPatch{Fields: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateWorkItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetSentBackCommit(ctx, item.ID); err != nil || *got != want {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
	if err := s.DeleteSentBackCommit(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	none("after delete")
}

func testPatchWorkItemStale(t *testing.T, s domain.Store) {
	ctx := context.Background()
	orig := seedWorkItem(t, s)

	// A concurrent writer (e.g. a webhook setting combine_branch) bumps
	// updated_at via the plain UpdateWorkItem path.
	concurrent := *orig
	concurrent.Fields = json.RawMessage(`{"combine_branch":"feat/y","a":1,"b":2}`)
	if err := s.UpdateWorkItem(ctx, &concurrent); err != nil {
		t.Fatal(err)
	}
	afterConcurrent, _ := s.GetWorkItem(ctx, orig.ID)
	if domain.SameTimestamp(afterConcurrent.UpdatedAt, orig.UpdatedAt) {
		// Same-microsecond write: force a distinct timestamp via a
		// patch so the stale check below is meaningful.
		if _, err := s.PatchWorkItem(ctx, orig.ID, &domain.WorkItemPatch{}); err != nil {
			t.Fatal(err)
		}
		afterConcurrent, _ = s.GetWorkItem(ctx, orig.ID)
	}

	_, err := s.PatchWorkItem(ctx, orig.ID, &domain.WorkItemPatch{
		Title:             ptr("stale save"),
		Fields:            json.RawMessage(`{}`),
		ExpectedUpdatedAt: ptr(orig.UpdatedAt),
	})
	if !errors.Is(err, domain.ErrStaleWrite) {
		t.Fatalf("stale patch err = %v, want ErrStaleWrite", err)
	}
	after, _ := s.GetWorkItem(ctx, orig.ID)
	if after.Title != "Title" || !after.UpdatedAt.Equal(afterConcurrent.UpdatedAt) {
		t.Fatalf("stale patch mutated item: %+v", after)
	}
	jsonEqual(t, after.Fields, `{"combine_branch":"feat/y","a":1,"b":2}`)
}

// testPRMerger checks that the record of who merged is replaced and deleted, and
// that a transition keeps its principal.
func testPRMerger(t *testing.T, s domain.Store) {
	ctx := context.Background()
	item := seedWorkItem(t, s)
	if m, err := s.GetPRMerger(ctx, item.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("new item: got %+v, %v, want ErrNotFound", m, err)
	}
	want := domain.PRMerger{WorkItemID: item.ID, Number: 8, Head: "bbb", Kind: "user", Principal: "sub-ann"}
	for _, m := range []domain.PRMerger{{WorkItemID: item.ID, Number: 7, Head: "aaa", Kind: "agent", Principal: "bot"}, want} {
		if err := s.SetPRMerger(ctx, &m); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.GetPRMerger(ctx, item.ID); err != nil || *got != want {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
	for range 2 {
		if err := s.DeletePRMerger(ctx, item.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.GetPRMerger(ctx, item.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("after delete: err = %v", err)
	}
	tmpl, err := s.GetTemplate(ctx, "tpl_w")
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Transitions = append(tmpl.Transitions, domain.Transition{ID: "trn_w", TemplateID: tmpl.ID, Key: "w", Name: "W",
		FromStepID: item.CurrentStepID, ToStepID: item.CurrentStepID})
	if err := s.UpdateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	h := domain.TransitionHistory{ID: "th_principal", WorkItemID: item.ID, FromStepID: item.CurrentStepID, ToStepID: item.CurrentStepID,
		TransitionID: "trn_w", TriggeredBy: "ann", PrincipalKind: "user", Principal: "sub-ann"}
	if err := s.RecordTransition(ctx, &h); err != nil {
		t.Fatal(err)
	}
	if hist, err := s.GetTransitionHistory(ctx, item.ID); err != nil || len(hist) != 1 || hist[0].PrincipalKind != "user" || hist[0].Principal != "sub-ann" {
		t.Fatalf("history = %+v, %v", hist, err)
	}
}

// testPRRework checks that the rework record is replaced, that item writes
// leave it alone, and that it goes with its item.
func testPRRework(t *testing.T, s domain.Store) {
	ctx := context.Background()
	item := seedWorkItem(t, s)
	if r, err := s.GetPRRework(ctx, item.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("new item: got %+v, %v, want ErrNotFound", r, err)
	}
	if err := s.DeletePRRework(ctx, item.ID); err != nil {
		t.Fatalf("delete without a record: %v", err)
	}
	want := domain.PRRework{WorkItemID: item.ID, Head: "bbb", Reason: "CI failed"}
	for _, r := range []domain.PRRework{{WorkItemID: item.ID, Head: "aaa", Reason: "old"}, want} {
		if err := s.SetPRRework(ctx, &r); err != nil {
			t.Fatal(err)
		}
	}
	for name, p := range map[string]*domain.WorkItemPatch{
		"fields":       {Fields: json.RawMessage(`{"pr_rework":false,"pr_rework_head":"evil"}`)},
		"fields_patch": {FieldsPatch: map[string]json.RawMessage{"pr_rework": json.RawMessage(`null`)}},
		"empty fields": {Fields: json.RawMessage(`{}`)},
	} {
		if _, err := s.PatchWorkItem(ctx, item.ID, p); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetPRRework(ctx, item.ID); err != nil || *got != want {
			t.Fatalf("%s: got %+v, %v, want %+v", name, got, err, want)
		}
	}
	if err := s.UpdateWorkItem(ctx, item); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetPRRework(ctx, item.ID); err != nil || *got != want {
		t.Fatalf("after update: got %+v, %v, want %+v", got, err, want)
	}
	if err := s.DeletePRRework(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetPRRework(ctx, item.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("after delete: err = %v", err)
	}
}
