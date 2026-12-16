// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	tipA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tipB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	tipC = "cccccccccccccccccccccccccccccccccccccccc"
)

// newSentBackFixture returns an item that is in progress for the first time,
// with feat/x at tipA.
func newSentBackFixture(t *testing.T) *workerFixture {
	t.Helper()
	f := newWorkCheckFixture(t, workCheckRuntime, `{"combine_branch":"feat/x"}`)
	f.combine.tips = map[string]string{"org/fallback:feat/x": tipA}
	return f
}

func (f *workerFixture) push(tip string) { f.combine.tips["org/fallback:feat/x"] = tip }

func (f *workerFixture) patchFields(t *testing.T, patch string) {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(patch), &m); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.PatchWorkItem(context.Background(), "wi_wk", &domain.WorkItemPatch{FieldsPatch: m}); err != nil {
		t.Fatal(err)
	}
}

func (f *workerFixture) passes(t *testing.T) {
	t.Helper()
	if err := f.handIn(TransitionRequest{}); err != nil {
		t.Fatalf("hand-in: %v", err)
	}
	if c, err := f.store.GetSentBackCommit(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("record after hand-in = %+v, %v, want none", c, err)
	}
}

func (f *workerFixture) refused(t *testing.T, wantText ...string) {
	t.Helper()
	err := f.handIn(TransitionRequest{})
	if !errors.Is(err, domain.ErrHandInRefused) {
		t.Fatalf("err = %v, want ErrHandInRefused", err)
	}
	for _, s := range append(wantText, "sent back", "git push origin HEAD:refs/heads/", "has not moved") {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not mention %q", err, s)
		}
	}
	w, err := f.store.GetWorkItem(context.Background(), "wi_wk")
	if err != nil || w.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("item = %+v, %v, want it in progress", w, err)
	}
}

// sendBack hands the item in, takes it to the publish gate and rejects it.
func (f *workerFixture) sendBack(t *testing.T) {
	t.Helper()
	f.passes(t)
	f.transition(t, "trn_df_gate")
	f.reject(t)
}

func TestSentBack_NeedsAnotherTip(t *testing.T) {
	f := newSentBackFixture(t)
	f.sendBack(t)
	f.refused(t, tipA)
	f.refused(t, tipA) // a refusal does not use up the record

	// Any other tip passes: a fake push cannot tell a new commit from a
	// force-push, and neither does the check.
	f.push(tipB)
	f.sendBack(t)
	f.refused(t, tipB)

	// Only the latest rejection counts.
	f.push(tipA)
	f.passes(t)
}

func TestSentBack_RecordsTipAtRejection(t *testing.T) {
	f := newSentBackFixture(t)
	f.passes(t)
	f.transition(t, "trn_df_gate")
	f.push(tipB) // pushed during the review
	f.reject(t)
	f.refused(t, tipB)
}

func TestSentBack_ChangedBranch(t *testing.T) {
	f := newSentBackFixture(t)
	f.sendBack(t)
	f.combine.tips["org/fallback:feat/y"] = tipA
	f.patchFields(t, `{"combine_branch":"feat/y"}`)
	f.refused(t, tipA, `"feat/y"`, `as branch "feat/x"`)
	f.combine.tips["org/fallback:feat/y"] = tipC
	f.passes(t)
}

func TestSentBack_CombineDownDuringRejection(t *testing.T) {
	f := newSentBackFixture(t)
	f.passes(t)
	f.transition(t, "trn_df_gate")
	// A leftover of an earlier round must not count for this one.
	if err := f.store.SetSentBackCommit(context.Background(), &domain.SentBackCommit{WorkItemID: "wi_wk", Repo: "org/fallback", Branch: "feat/x", Commit: tipA}); err != nil {
		t.Fatal(err)
	}
	f.combine.err = fmt.Errorf("%w: refused", domain.ErrRuntimeUnavailable)
	f.reject(t)
	w, err := f.store.GetWorkItem(context.Background(), "wi_wk")
	if err != nil || w.CurrentStepID != "stp_df_in_progress" {
		t.Fatalf("item = %+v, %v, want it in progress", w, err)
	}
	f.combine.err = nil
	f.passes(t)
}

func TestSentBack_Override(t *testing.T) {
	f := newSentBackFixture(t)
	f.sendBack(t)
	req := TransitionRequest{OverrideWorkCheck: true, Reason: "text only", CallerIDs: []string{"flow-dev"}}
	if err := f.handIn(req); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("worker override: err = %v, want ErrPermissionDenied", err)
	}
	f.refused(t, tipA)
	req.CallerIDs = []string{"flow-lead"}
	if err := f.handIn(req); err != nil {
		t.Fatalf("lead override: %v", err)
	}
	if _, err := f.store.GetSentBackCommit(context.Background(), "wi_wk"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("record after override: err = %v, want ErrNotFound", err)
	}
	// Rejected again, the same commit needs new work again.
	f.transition(t, "trn_df_gate")
	f.reject(t)
	f.refused(t, tipA)
}

func TestSentBack_FieldsCannotClearRecord(t *testing.T) {
	f := newSentBackFixture(t)
	f.sendBack(t)
	f.patchFields(t, `{"sent_back_commit":null,"commit_sha":"x","last_hook_error":null}`)
	f.refused(t, tipA)
	if _, err := f.store.PatchWorkItem(context.Background(), "wi_wk", &domain.WorkItemPatch{Fields: json.RawMessage(`{"combine_branch":"feat/x"}`)}); err != nil {
		t.Fatal(err)
	}
	f.refused(t, tipA)
}

// TestSentBack_NormalTransitions uses a template whose review step is no gate
// and whose work can be paused.
func TestSentBack_NormalTransitions(t *testing.T) {
	ctx := context.Background()
	f := newSentBackFixture(t)
	const id = "tpl_o"
	if err := f.store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: id, Name: "o", Version: 1,
		Steps: []domain.Step{
			{ID: "o_work", TemplateID: id, Key: "work", Name: "W", Type: domain.StepTypeTask},
			{ID: "o_review", TemplateID: id, Key: "review", Name: "R", Type: domain.StepTypeTask, Position: 1},
			{ID: "o_paused", TemplateID: id, Key: "paused", Name: "P", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "o_hand_in", TemplateID: id, Key: "hand_in", Name: "H", FromStepID: "o_work", ToStepID: "o_review"},
			{ID: "o_back", TemplateID: id, Key: "back", Name: "B", FromStepID: "o_review", ToStepID: "o_work"},
			{ID: "o_pause", TemplateID: id, Key: "pause", Name: "P", FromStepID: "o_work", ToStepID: "o_paused"},
			{ID: "o_resume", TemplateID: id, Key: "resume", Name: "R", FromStepID: "o_paused", ToStepID: "o_work"},
		},
		IntegrationHooks: []domain.IntegrationHook{{ID: "ih_o", TemplateID: id, TransitionID: "o_hand_in", Event: "on_transition",
			AdapterType: "combine", Action: actionRequireCommits, Config: json.RawMessage(`{"repo":"org/fallback"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_o", TemplateID: id, TemplateVersion: 1, TeamID: "t", Name: "o"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi_o", InstanceID: "ins_o", Title: "O", CurrentStepID: "o_work", Fields: json.RawMessage(`{"combine_branch":"feat/x"}`)}); err != nil {
		t.Fatal(err)
	}
	move := func(tr string, want error) {
		t.Helper()
		if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: "wi_o", TransitionID: tr}); !errors.Is(err, want) {
			t.Fatalf("%s: err = %v, want %v", tr, err, want)
		}
	}
	// Returning from a pause before any hand-in is not a rejection.
	move("o_pause", nil)
	move("o_resume", nil)
	move("o_hand_in", nil)

	move("o_back", nil)
	move("o_hand_in", domain.ErrHandInRefused)
	// A pause neither clears the record nor replaces it with unreviewed work.
	move("o_pause", nil)
	move("o_resume", nil)
	move("o_hand_in", domain.ErrHandInRefused)
	f.push(tipB)
	move("o_pause", nil)
	move("o_resume", nil)
	move("o_hand_in", nil)
}
