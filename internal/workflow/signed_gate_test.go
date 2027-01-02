// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/media"
	"github.com/Work-Fort/Flow/internal/media/s3test"
)

var testSignature = &domain.ApprovalSignature{KeyID: "k", Algorithm: "a", Statement: []byte("s"), Signature: []byte("x")}

func TestRequireSignature_Decisions(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	f.item(t, "wi_open", "")
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: "wi_open", Options: []domain.GateCardOption{
		{Label: "Publish", Action: domain.GateCardApprove, TransitionID: "publish"}, {Label: "Rework", Action: domain.GateCardReject}}})
	if err != nil {
		t.Fatal(err)
	}
	inner := f.svc.store
	f.svc.store = gateStore{inner, func(a *domain.ApprovalConfig) { a.RequireSignature = true }}

	// The card was posted before the gate required signatures.
	for i, selected := range [][]string{{"A"}, {"B"}} {
		out, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: int64(i + 1),
			Responder: "kaz", ResponderType: "user", SelectedIDs: selected, Note: "redo"})
		if out != GateCardOutcomeDenied {
			t.Errorf("card answer %v = %s, %v", selected, out, err)
		}
	}
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: "wi_open"}); !errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("new card: %v", err)
	}
	approve := ApproveRequest{WorkItemID: "wi_open", CallerID: "kaz", TransitionID: "tr_publish"}
	reject := RejectRequest{WorkItemID: "wi_open", CallerID: "kaz", Comment: "redo"}
	if _, err := f.svc.ApproveItem(ctx, approve); !errors.Is(err, domain.ErrSignatureRequired) {
		t.Errorf("unsigned approval: %v", err)
	}
	if _, err := f.svc.RejectItem(ctx, reject); !errors.Is(err, domain.ErrSignatureRequired) {
		t.Errorf("unsigned rejection: %v", err)
	}
	if n := len(f.approvals(t, "wi_open")); n != 0 || f.stepOf(t, "wi_open") != "stp_review" {
		t.Fatalf("%d decisions, item at %s", n, f.stepOf(t, "wi_open"))
	}
	d, err := f.svc.GateDecisions(ctx, "wi_open", approve, reject)
	if err != nil || !d.RequireSignature {
		t.Errorf("decisions = %+v, %v", d, err)
	}

	approve.Signature, reject.Signature = testSignature, testSignature
	if _, err := f.svc.RejectItem(ctx, reject); err != nil {
		t.Fatal(err)
	}
	f.item(t, "wi_2", "")
	approve.WorkItemID = "wi_2"
	if _, err := f.svc.ApproveItem(ctx, approve); err != nil {
		t.Fatal(err)
	}
	if a, b := f.stepOf(t, "wi_open"), f.stepOf(t, "wi_2"); a != "stp_draft" || b != "stp_published" {
		t.Errorf("items at %s and %s", a, b)
	}
}

func TestRequireSignature_ApproveCommit(t *testing.T) {
	f := newCloseFixture(t, "stp_df_github_pr_open")
	f.svc.store = gateStore{f.svc.store, func(a *domain.ApprovalConfig) { a.RequireSignature = true }}
	_, err := f.svc.ApproveCommit(context.Background(), ApproveCommitRequest{WorkItemID: "wi_pr", Commit: strings.Repeat("a", 40), CallerIDs: []string{"lead"}})
	if !errors.Is(err, domain.ErrSignatureRequired) {
		t.Fatalf("err = %v", err)
	}
}

// closeTargetStore makes the publish gate's close transition lead to target.
type closeTargetStore struct {
	domain.Store
	target string
}

func (s closeTargetStore) GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error) {
	tmpl, err := s.Store.GetTemplate(ctx, id)
	if err == nil {
		for i := range tmpl.Transitions {
			if tmpl.Transitions[i].ID == "trn_df_gate_close" {
				tmpl.Transitions[i].ToStepID = s.target
			}
		}
	}
	return tmpl, err
}

func TestClose_ByNonApprover(t *testing.T) {
	for name, tc := range map[string]struct {
		allow  bool
		target string
		reason string
		want   error
	}{
		"opted in":                {true, "stp_df_done", "Withdrawn", nil},
		"opted in, no reason":     {true, "stp_df_done", "", domain.ErrValidation},
		"not opted in":            {false, "stp_df_done", "Withdrawn", domain.ErrPermissionDenied},
		"target is not terminal":  {true, "stp_df_in_progress", "Withdrawn", domain.ErrPermissionDenied},
		"neither opted nor final": {false, "stp_df_in_progress", "Withdrawn", domain.ErrPermissionDenied},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCloseFixture(t, "stp_df_publish_gate")
			f.svc = New(gateStore{closeTargetStore{f.store, tc.target}, func(a *domain.ApprovalConfig) {
				a.ApproverRoleID, a.AllowNonApproverClose = "publisher", tc.allow
			}}, fakeRoles{roles: map[string]string{"lead": "publisher", "other": "developer"}}, evaluators.New()).WithForges(f.svc.forges)
			err := f.close(t, TransitionRequest{ActorAgentID: "other", CallerIDs: []string{"other"}, Reason: tc.reason})
			if !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				f.assertAt(t, "stp_df_publish_gate")
				return
			}
			f.assertAt(t, "stp_df_done")
		})
	}
	// The setting lets nobody approve or leave the gate another way.
	f := newCloseFixture(t, "stp_df_publish_gate")
	f.svc = New(gateStore{f.store, func(a *domain.ApprovalConfig) { a.ApproverRoleID, a.AllowNonApproverClose = "publisher", true }},
		fakeRoles{roles: map[string]string{"other": "developer"}}, evaluators.New()).WithForges(f.svc.forges)
	if _, err := f.svc.ApproveItem(context.Background(), ApproveRequest{WorkItemID: "wi_pr", CallerID: "other"}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Errorf("approve: %v", err)
	}
	f.assertAt(t, "stp_df_publish_gate")
}

func TestItemHints(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	mine, other := f.svc.ItemHints().Subscribe("ins_show"), f.svc.ItemHints().Subscribe("ins_other")
	f.item(t, "wi_1", "")
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: "wi_1", CallerID: "kaz"}); err != nil {
		t.Fatal(err)
	}
	f.item(t, "wi_2", "")
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: "wi_2", CallerID: "kaz", TransitionID: "tr_publish"}); err != nil {
		t.Fatal(err)
	}
	f.svc.ItemHints().Close()
	var got []string
	for h := range mine.Events() {
		got = append(got, h.WorkItemID+" "+h.Event)
	}
	want := []string{"wi_1 item.entered_step", "wi_1 gate.rejected", "wi_1 item.entered_step",
		"wi_2 item.entered_step", "wi_2 gate.approved", "wi_2 item.entered_step"}
	if !slices.Equal(got, want) {
		t.Errorf("hints = %q, want %q", got, want)
	}
	if h, ok := <-other.Events(); ok {
		t.Errorf("hint for another instance: %+v", h)
	}
	mine.Close() // again is fine
	if _, ok := <-f.svc.ItemHints().Subscribe("ins_show").Events(); ok {
		t.Error("subscribed after the hub closed")
	}
}

func TestItemHints_CommentsAndAttachments(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	withTestMedia(t, f.svc, 64)
	w := f.item(t, "wi_1", "")
	mine, other := f.svc.ItemHints().Subscribe("ins_show"), f.svc.ItemHints().Subscribe("ins_other")
	check := func(what string, want ...string) {
		t.Helper()
		var got []string
		for len(mine.Events()) > 0 {
			h := <-mine.Events()
			if h.InstanceID != w.InstanceID || h.WorkItemID != w.ID {
				t.Errorf("%s: hint = %+v", what, h)
			}
			got = append(got, h.Event)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: hints = %q, want %q", what, got, want)
		}
	}

	a, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "a.txt", Body: strings.NewReader("hi"), Size: 2})
	if err != nil {
		t.Fatal(err)
	}
	check("attach", HintAttachmentCreated)
	if err := f.svc.DeleteAttachment(ctx, w.ID, a.ID, "kaz"); err != nil {
		t.Fatal(err)
	}
	check("delete attachment", HintAttachmentDeleted)

	c, _, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	check("comment", HintCommentCreated)
	// The comment gets the message its notice became.
	if _, n, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "y", NotifySharkfin: true}); err != nil || n.MessageID == 0 {
		t.Fatalf("notice = %+v, %v", n, err)
	}
	check("comment with a notice", HintCommentCreated, HintCommentUpdated)
	body := "z"
	if _, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: w.ID, CommentID: c.ID, Body: &body, Caller: "kaz"}); err != nil {
		t.Fatal(err)
	}
	check("edit", HintCommentUpdated)
	for _, want := range [][]string{{HintCommentDeleted}, nil} { // again changes nothing
		if _, err := f.svc.DeleteComment(ctx, w.ID, c.ID, "kaz", false); err != nil {
			t.Fatal(err)
		}
		check("delete", want...)
	}

	// What is refused changes nothing.
	if _, _, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz"}); err == nil {
		t.Error("empty comment accepted")
	}
	if _, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: w.ID, CommentID: c.ID, Body: &body, Caller: "kaz"}); err == nil {
		t.Error("deleted comment edited")
	}
	check("refused")
	if n := len(other.Events()); n != 0 {
		t.Errorf("%d hints for another instance", n)
	}
}

// A file sent straight to the object storage is an attachment from its commit on.
func TestItemHints_DirectUpload(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	store, err := media.NewS3Store(media.S3Config{Endpoint: s3test.New(t).URL, Bucket: s3test.Name, Region: s3test.Region,
		AccessKey: s3test.AccessKey, SecretKey: s3test.SecretKey, Direct: true})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := media.NewSigner([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	f.svc.WithMedia(MediaConfig{Store: store, Signer: signer, MaxUploadBytes: 64})
	mine, other := f.svc.ItemHints().Subscribe("ins_show"), f.svc.ItemHints().Subscribe("ins_other")

	u, put, err := f.svc.InitUpload(ctx, InitUploadRequest{WorkItemID: w.ID, Filename: "a.txt", SizeBytes: 2, CreatedBy: "kaz"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CommitUpload(ctx, w.ID, u.ID, "kaz"); !errors.Is(err, ErrUploadIncomplete) {
		t.Fatalf("commit without the file: %v", err)
	}
	if n := len(mine.Events()); n != 0 {
		t.Fatalf("%d hints before the commit", n)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, put.URL, strings.NewReader("hi"))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range put.Headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("put = %d", res.StatusCode)
	}

	// A repeated commit hints again: the first may have ended before its hint.
	want := ItemHint{InstanceID: w.InstanceID, WorkItemID: w.ID, Event: HintAttachmentCreated}
	for _, what := range []string{"commit", "repeated commit"} {
		if _, err := f.svc.CommitUpload(ctx, w.ID, u.ID, "kaz"); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if n := len(mine.Events()); n != 1 {
			t.Fatalf("%s: %d hints", what, n)
		}
		if h := <-mine.Events(); h != want {
			t.Errorf("%s: hint = %+v", what, h)
		}
	}
	if n := len(other.Events()); n != 0 {
		t.Errorf("%d hints for another instance", n)
	}
}

// A subscriber that falls behind is cut off instead of missing hints.
func TestItemHints_SlowSubscriber(t *testing.T) {
	var hub ItemHints
	sub := hub.Subscribe("ins")
	for i := range itemHintBuffer + 5 {
		hub.send(ItemHint{InstanceID: "ins", WorkItemID: fmt.Sprint(i)})
	}
	n := 0
	for range sub.Events() {
		n++
	}
	if n != itemHintBuffer {
		t.Errorf("%d hints before the end, want %d", n, itemHintBuffer)
	}
}

func TestRules_Wake(t *testing.T) {
	ctx := context.Background()
	f := newRulesFixture(t)
	var wakes []RuleWake
	var fail error
	f.svc.WithRuleWakes(func(_ context.Context, w RuleWake) error {
		wakes = append(wakes, w)
		return fail
	})
	inst := f.addInstance(t, "asks", nil, domain.InstanceRule{Key: "tell", On: domain.TriggerItemEnteredStep,
		When: `to_step == "done" && transition != "withdraw" && item.fields.outcome != "handled_elsewhere" && has(item.fields.notify)`,
		Do:   []domain.RuleAction{{Wake: &domain.RuleWake{AgentID: "{{item.fields.notify}}", Prompt: "Look at the item."}}}})
	tmpl, err := f.store.GetTemplate(ctx, rulesTemplate)
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Transitions = append(tmpl.Transitions, domain.Transition{ID: "tr_withdraw", TemplateID: rulesTemplate, Key: "withdraw", Name: "Withdraw", FromStepID: "stp_doing", ToStepID: "stp_done"},
		domain.Transition{ID: "tr_finish", TemplateID: rulesTemplate, Key: "finish", Name: "Finish", FromStepID: "stp_doing", ToStepID: "stp_done"})
	if err := f.store.UpdateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	run := func(id, fields, tr string) {
		t.Helper()
		f.newItem(t, inst.ID, id, fields)
		for _, tr := range []string{"tr_start", tr} {
			if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: id, TransitionID: tr, ActorAgentID: "broker"}); err != nil {
				t.Fatal(err)
			}
			f.svc.WaitRules()
		}
	}
	run("wi_withdrawn", `{"notify":"agent-a","outcome":""}`, "tr_withdraw")
	run("wi_elsewhere", `{"notify":"agent-a","outcome":"handled_elsewhere"}`, "tr_finish")
	run("wi_nobody", `{"outcome":""}`, "tr_finish")
	if len(wakes) != 0 {
		t.Fatalf("wakes of excluded closes: %+v", wakes)
	}
	run("wi_done", `{"notify":"agent-a","outcome":"ok"}`, "tr_finish")
	if len(wakes) != 1 {
		t.Fatalf("wakes = %+v", wakes)
	}
	w := wakes[0]
	if w.AgentID != "agent-a" || w.Prompt != "Look at the item." || w.WorkItemID != "wi_done" || w.StepID != "stp_done" ||
		w.InstanceID != inst.ID || w.Rule != "tell" || w.Event != domain.TriggerItemEnteredStep || !strings.HasPrefix(w.WakeID, "wak_") {
		t.Errorf("wake = %+v", w)
	}
	// A wake that is queued already is not a failure; another item has another ID.
	fail = domain.ErrAlreadyExists
	run("wi_done2", `{"notify":"agent-a","outcome":"ok"}`, "tr_finish")
	if len(wakes) != 2 || wakes[1].WakeID == w.WakeID {
		t.Errorf("wakes = %+v", wakes)
	}
	runs, err := f.store.ListRuleRuns(ctx, inst.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range runs {
		if r.Status == domain.RuleRunFailed {
			t.Errorf("failed run: %+v", r)
		}
	}
}

func TestValidateRules_Wake(t *testing.T) {
	check := func(a domain.RuleAction) error {
		return evaluators.New().ValidateRules([]domain.InstanceRule{{Key: "r", On: domain.TriggerItemEnteredStep, Do: []domain.RuleAction{a}}})
	}
	for name, w := range map[string]*domain.RuleWake{
		"no agent":        {Prompt: "p"},
		"no prompt":       {AgentID: "a", Prompt: " "},
		"templated text":  {AgentID: "a", Prompt: "Do {{item.title}}"},
		"long prompt":     {AgentID: "a", Prompt: strings.Repeat("x", domain.MaxRuleTemplate+1)},
		"broken template": {AgentID: "{{unclosed", Prompt: "p"},
	} {
		if err := check(domain.RuleAction{Wake: w}); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	good := &domain.RuleWake{AgentID: "a", Prompt: "p"}
	if err := check(domain.RuleAction{Wake: good}); err != nil {
		t.Error(err)
	}
	if err := check(domain.RuleAction{Wake: good, Link: &domain.RuleLink{}}); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("two actions: %v", err)
	}
	var a domain.RuleAction
	if err := json.Unmarshal([]byte(`{"wake":{"agent_id":"a","prompt":"p"}}`), &a); err != nil || a.Kind() != "wake" {
		t.Errorf("action = %+v, %v", a, err)
	}
}
