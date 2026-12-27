// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

type callingKey struct{}

// fakeExternal: names starting with "t-" are outside callers, who may write
// items of the instances in writable.
type fakeExternal struct{ writable map[string]bool }

func (fakeExternal) Calling(ctx context.Context) bool { return ctx.Value(callingKey{}) != nil }
func (fakeExternal) OwnsName(_ context.Context, name string) bool {
	return strings.HasPrefix(name, "t-")
}
func (f fakeExternal) CanWrite(_ context.Context, inst *domain.WorkflowInstance) (bool, error) {
	return f.writable[inst.ID], nil
}

func TestRules_GateCardOutsideAttachments(t *testing.T) {
	const field = "{{item.fields.preview}}"
	for name, tc := range map[string]struct {
		attachment, option string
		fields             string
		writable, marked   bool
		calling            bool
		refused            bool
	}{
		"internal item":                    {attachment: field, fields: `{"preview":"att_poster"}`},
		"outside item":                     {attachment: field, fields: `{"preview":"att_poster"}`, marked: true, refused: true},
		"outside item, option":             {option: field, fields: `{"preview":"att_poster"}`, marked: true, refused: true},
		"outside item, title":              {attachment: "{{source.title}}", marked: true, refused: true},
		"writable instance":                {attachment: field, fields: `{"preview":"att_poster"}`, writable: true, refused: true},
		"outside caller":                   {attachment: field, fields: `{"preview":"att_poster"}`, calling: true, refused: true},
		"writable instance, event text":    {attachment: "{{comment}}{{actor}}", writable: true, refused: true},
		"outside item, ID in the rule":     {attachment: "att_poster", marked: true, writable: true},
		"outside item, ID in a var":        {attachment: "{{vars.poster}}", option: "{{poster}}", marked: true, writable: true},
		"outside item, field without a ID": {attachment: field, marked: true, writable: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			card := &domain.RuleGateCard{Options: []domain.RuleGateCardOption{{Label: "Go", Action: "approve", AttachmentID: tc.option}}}
			if tc.attachment != "" {
				card.AttachmentIDs = []string{tc.attachment}
			}
			f := newGateCardFixture(t, domain.InstanceRule{Key: "ask", On: domain.TriggerItemEnteredStep, When: `step == "review"`,
				Vars: map[string]string{"poster": "att_poster"}, Do: []domain.RuleAction{{GateCard: card}}})
			f.svc.WithExternalCallers(fakeExternal{writable: map[string]bool{f.inst.ID: tc.writable}})
			if tc.marked {
				if err := f.store.MarkExternalEdit(ctx, "wi_1"); err != nil {
					t.Fatal(err)
				}
			}
			if tc.calling {
				ctx = context.WithValue(ctx, callingKey{}, true)
			}
			w := &domain.WorkItem{ID: "wi_1", InstanceID: f.inst.ID, Title: "att_poster", CurrentStepID: "stp_draft", Priority: domain.PriorityNormal, Fields: json.RawMessage(tc.fields)}
			if err := f.store.CreateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
			if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: w.ID, TransitionID: "tr_submit", ActorAgentID: "show-dev"}); err != nil {
				t.Fatal(err)
			}
			f.svc.WaitRules()
			runs, err := f.store.ListRuleRuns(ctx, f.inst.ID, 1)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs = %+v, %v", runs, err)
			}
			if !tc.refused {
				if runs[0].Status != domain.RuleRunSucceeded || len(f.chat.questions) != 1 {
					t.Fatalf("run = %+v, questions = %+v", runs[0], f.chat.questions)
				}
				return
			}
			if runs[0].Status != domain.RuleRunFailed || runs[0].Attempts != 1 || len(f.chat.questions)+len(f.chat.uploads) != 0 ||
				!strings.Contains(runs[0].Error, "outside accounts") {
				t.Fatalf("run = %+v, questions = %+v, uploads = %v", runs[0], f.chat.questions, f.chat.uploads)
			}
		})
	}
}

// Text of outside callers stays marked when a rule copies it.
func TestRules_CopiedOutsideTextIsMarked(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t,
		domain.InstanceRule{Key: "copy", On: domain.TriggerItemEnteredStep, When: `step == "review"`, Do: []domain.RuleAction{
			{CreateItem: &domain.RuleCreateItem{Title: "Copy", Fields: map[string]string{"preview": "{{source.fields.preview}}"}}}}},
		domain.InstanceRule{Key: "plain", On: domain.TriggerItemEnteredStep, When: `step == "review"`, Do: []domain.RuleAction{
			{CreateItem: &domain.RuleCreateItem{Title: "Plain"}}}},
		domain.InstanceRule{Key: "note", On: domain.TriggerGateRejected, Do: []domain.RuleAction{
			{UpdateFields: &domain.RuleUpdateFields{Fields: map[string]string{"preview": "{{comment}}"}}}}},
	)
	f.svc.WithExternalCallers(fakeExternal{})
	marked := func(id string) bool {
		t.Helper()
		m, err := f.store.ExternallyEdited(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	if err := f.store.MarkExternalEdit(ctx, "wi_out"); err != nil {
		t.Fatal(err)
	}
	for id, outside := range map[string]bool{"wi_in": false, "wi_out": true} {
		f.item(t, id, `{"preview":"att_poster"}`)
		f.svc.WaitRules()
		runs, err := f.store.ListRuleRuns(ctx, f.inst.ID, 2)
		if err != nil || len(runs) != 2 {
			t.Fatalf("runs = %+v, %v", runs, err)
		}
		for _, r := range runs {
			if len(r.ItemIDs) != 1 || marked(r.ItemIDs[0]) != (outside && r.RuleKey == "copy") {
				t.Errorf("%s: run = %+v, marked %v", id, r, len(r.ItemIDs) == 1 && marked(r.ItemIDs[0]))
			}
		}
	}

	// A chat answer of an outside person becomes a field.
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: "wi_in", For: []string{"t-bob"}})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: card.QuestionMessageID, ReplyMessageID: 9, Responder: "t-bob",
		ResponderType: "user", OtherText: "att_poster"})
	if err != nil || outcome != GateCardOutcomeRejected {
		t.Fatalf("answer = %s, %v", outcome, err)
	}
	f.svc.WaitRules()
	if !marked("wi_in") {
		t.Error("an outside person's comment was copied into an item without marking it")
	}
}
