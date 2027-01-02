// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func cardSteps(steps []domain.ChatQuestionStep) string {
	var out []string
	for _, s := range steps {
		out = append(out, s.Label+":"+s.State)
	}
	return strings.Join(out, " ")
}

// say answers a card in chat with an option and a note.
func (f *pinnedFixture) say(c *domain.GateCard, who, kind, want string, response int64, option, note string) {
	f.t.Helper()
	f.reply++
	got, err := f.svc.AnswerGateCard(f.t.Context(), GateCardAnswer{QuestionMessageID: c.QuestionMessageID, ReplyMessageID: f.reply,
		Responder: who, ResponderType: kind, SelectedIDs: []string{option}, Note: note, ResponseID: response})
	f.must(err)
	if got != want {
		f.t.Fatalf("answer of %s: %s %q = %s, want %s", who, option, note, got, want)
	}
}

// TestDecisionCardPromptAndNoteRules checks what a card shows about its item,
// and that a note may go with an approval and must go with a rejection.
func TestDecisionCardPromptAndNoteRules(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true})
		lastComment := func(id string) string {
			t.Helper()
			list, err := store.ListApprovals(t.Context(), id, "d_gate")
			f.must(err)
			if len(list) == 0 {
				return ""
			}
			return list[len(list)-1].Comment
		}
		f.design("wi_1")
		c := f.card("wi_1", CreateGateCardRequest{For: []string{"kaz", "flow-lead"}})
		q := f.chat.questions[0]
		if want := (domain.ChatQuestionHeader{Title: "wi_1", Subtitle: "Workflows · design · wi_1", Icon: "workflow", ActionLabel: "Open", ActionURL: "/flow/work-items/wi_1"}); q.Header == nil || *q.Header != want {
			t.Fatalf("header = %+v, want %+v", q.Header, want)
		}
		if got := cardSteps(q.Steps); got != "Draft:done Review:current Done:upcoming" {
			t.Fatalf("steps = %s", got)
		}
		if len(q.Options) != 2 || q.AllowOther || q.Options[0].Label != "Approve" || !q.Options[0].AllowNote || q.Options[0].RequiresNote ||
			q.Options[1].Label != "Send back" || !q.Options[1].AllowNote || !q.Options[1].RequiresNote {
			t.Fatalf("options = %+v", q.Options)
		}
		saved, err := store.GetGateCardByMessageID(t.Context(), c.QuestionMessageID)
		f.must(err)
		if !slices.Equal(saved.Options, c.Options) || !saved.Options[1].RequiresNote {
			t.Fatalf("saved options = %+v", saved.Options)
		}

		// Sending back needs a note, in chat and in Flow.
		f.say(c, "kaz", "user", GateCardOutcomeDenied, 1, "B", "")
		f.say(c, "kaz", "user", GateCardOutcomeDenied, 1, "B", " \n ")
		f.answer(c, "kaz", "user", GateCardOutcomeDenied, []string{"B"}, "an older client's free text")
		kaz := personCaller("kaz")
		for _, comment := range []string{"", " \t"} {
			_, err := f.svc.RejectItem(t.Context(), RejectRequest{WorkItemID: "wi_1", AgentID: "kaz", CallerID: "kaz", AuthMethod: kaz.auth, Approver: kaz.who, Comment: comment})
			if !errors.Is(err, domain.ErrValidation) || !strings.Contains(err.Error(), "Say what should change") {
				t.Fatalf("rejection with comment %q: %v", comment, err)
			}
		}
		// Who may not decide learns that, not that a note is missing.
		lead := agentCaller("flow-lead")
		_, err = f.svc.RejectItem(t.Context(), RejectRequest{WorkItemID: "wi_1", AgentID: lead.name, CallerID: lead.name, AuthMethod: lead.auth, Approver: lead.who})
		f.denied("a lead at a human gate", err)
		f.say(c, "flow-lead", "agent", GateCardOutcomeDenied, 1, "A", "fine")
		f.say(c, "ann", "user", GateCardOutcomeDenied, 1, "A", "fine")
		if f.decisions("wi_1", "d_gate") != 0 {
			t.Fatal("a refused answer was recorded")
		}
		f.say(c, "kaz", "user", GateCardOutcomeRejected, 1, "B", "  Too wide  ")
		f.at("wi_1", "d_draft")
		if got := lastComment("wi_1"); got != "Too wide" {
			t.Fatalf("comment = %q", got)
		}

		// An approval may have one.
		f.must(f.move("wi_1", "d_submit"))
		f.say(f.card("wi_1", CreateGateCardRequest{}), "kaz", "user", GateCardOutcomeApproved, 2, "A", "Looks good!")
		f.at("wi_1", "d_done")
		if got := lastComment("wi_1"); got != "Looks good!" {
			t.Fatalf("comment = %q", got)
		}

		// Free text is no note: with Approve it never approves.
		f.design("wi_2")
		c = f.card("wi_2", CreateGateCardRequest{Options: []domain.GateCardOption{{Label: "Approve", Action: domain.GateCardApprove}}, AllowOther: new(true)})
		f.answer(c, "kaz", "user", GateCardOutcomeDenied, approveOnly, "but change the title")
		f.reply++
		out, err := f.svc.AnswerGateCard(t.Context(), GateCardAnswer{QuestionMessageID: c.QuestionMessageID, ReplyMessageID: f.reply, Responder: "kaz", ResponderType: "user",
			SelectedIDs: approveOnly, Note: "yes", OtherText: "but change the title"})
		if f.must(err); out != GateCardOutcomeDenied {
			t.Fatalf("note and free text = %s", out)
		}
		out, err = f.svc.AnswerGateCard(t.Context(), GateCardAnswer{QuestionMessageID: c.QuestionMessageID, ReplyMessageID: f.reply, Responder: "kaz", ResponderType: "user", Note: "yes"})
		if f.must(err); out != GateCardOutcomeDenied {
			t.Fatalf("note without an option = %s", out)
		}
		f.at("wi_2", "d_gate")

		// Cards posted before notes existed take none, and need none.
		f.must(store.CreateGateCard(t.Context(), &domain.GateCard{ID: "gc_old", WorkItemID: "wi_2", InstanceID: "ins_design", StepID: "d_gate", Channel: "design", QuestionMessageID: 5,
			Options: []domain.GateCardOption{{ID: "A", Label: "Approve", Action: domain.GateCardApprove}, {ID: "B", Label: "No", Action: domain.GateCardReject}}, CreatedAt: c.CreatedAt}))
		old := &domain.GateCard{QuestionMessageID: 5}
		f.say(old, "kaz", "user", GateCardOutcomeDenied, 3, "A", "fine")
		f.say(old, "kaz", "user", GateCardOutcomeRejected, 3, "B", "")
		f.at("wi_2", "d_draft")
	})
}

// The texts of a card fit the chat's limits and are one line each.
func TestDecisionCardTexts(t *testing.T) {
	inst := &domain.WorkflowInstance{Name: strings.Repeat("é", 400), ProjectID: "prj 1"}
	h := gateCardHeader(inst, &domain.WorkItem{ID: "wi_1", Title: "a\n\tb\x00c " + strings.Repeat("ü", 400)})
	if !strings.HasPrefix(h.Title, "a b c ü") || len(h.Title) > 500 || len(h.Subtitle) > 300 || !strings.HasSuffix(h.Subtitle, " · wi_1") ||
		h.ActionURL != "/flow/work-items/wi_1?project_id=prj+1" {
		t.Fatalf("header = %+v", h)
	}
	if h := gateCardHeader(inst, &domain.WorkItem{ID: "wi_1", Title: " "}); h.Title != "wi_1" {
		t.Fatalf("title of an item without one = %q", h.Title)
	}
	steps := gateCardSteps([]*domain.Step{{ID: "s", Name: strings.Repeat("x", 200)}}, "s")
	if len(steps[0].Label) > 80 {
		t.Fatalf("label has %d bytes", len(steps[0].Label))
	}
}

// TestDecisionCardBidirectionalOutcome checks that a card shows where the work
// went, whichever way it was decided, and only when it did move.
func TestDecisionCardBidirectionalOutcome(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 2})
		chat := &resolvingChat{gateChat: f.chat}
		f.svc.WithChat(chat)
		shown := func(n int) {
			t.Helper()
			if len(f.chat.outcomes) != n {
				t.Fatalf("outcomes = %+v, want %d", f.chat.outcomes, n)
			}
		}
		check := func(o domain.ChatQuestionOutcome, verb, detail, steps string) {
			t.Helper()
			if o.Verb != verb || o.Detail != detail || cardSteps(o.Steps) != steps {
				t.Fatalf("outcome = %+v", o)
			}
		}

		// One of two votes moves nothing, so nothing is shown.
		f.design("wi_1")
		c := f.card("wi_1", CreateGateCardRequest{})
		f.say(c, "kaz", "user", GateCardOutcomeApproved, 11, "A", "")
		f.at("wi_1", "d_gate")
		shown(0)
		// The last vote does. Its answer alone gets the outcome.
		c = f.card("wi_1", CreateGateCardRequest{})
		f.say(c, "ann", "user", GateCardOutcomeApproved, 12, "A", "fine")
		shown(1)
		if got := f.chat.outcomes[0]; got.messageID != c.QuestionMessageID || got.responseID != 12 {
			t.Fatalf("outcome is for %+v", got)
		}
		check(f.chat.outcomes[0].ChatQuestionOutcome, "approved", "The work moved to Done.", "Draft:done Review:done Done:current")
		f.say(c, "ann", "user", GateCardOutcomeStale, 12, "A", "fine")
		shown(1)
		if n := len(chat.resolutions()); n != 0 {
			t.Fatalf("%d cards answered in chat were resolved again", n)
		}

		// Sent back in chat.
		f.design("wi_2")
		c = f.card("wi_2", CreateGateCardRequest{For: []string{"kaz"}})
		f.say(c, "ann", "user", GateCardOutcomeDenied, 21, "B", "no")
		shown(1)
		f.say(c, "kaz", "user", GateCardOutcomeRejected, 21, "B", "no")
		shown(2)
		check(f.chat.outcomes[1].ChatQuestionOutcome, "sent back", "The work moved to Draft.", "Draft:current Review:upcoming Done:upcoming")

		// Decided in Flow: the card is resolved with its outcome.
		f.must(f.move("wi_2", "d_submit"))
		c = f.card("wi_2", CreateGateCardRequest{})
		f.must(f.approve("wi_2", personCaller("ann"), ""))
		if n := len(chat.resolutions()); n != 0 {
			t.Fatalf("one of two votes resolved %d cards", n)
		}
		f.must(f.approve("wi_2", personCaller("kaz"), ""))
		f.say(c, "kaz", "user", GateCardOutcomeStale, 22, "A", "")
		f.design("wi_3")
		f.card("wi_3", CreateGateCardRequest{})
		f.must(f.reject("wi_3", personCaller("kaz")))
		shown(2)
		res := chat.resolutions()
		if len(res) != 2 || res[0].ResolvedBy != "kaz" || res[0].Outcome == nil || res[1].Outcome == nil || !slices.Equal(res[1].Choices, []string{"B"}) {
			t.Fatalf("resolutions = %+v", res)
		}
		check(*res[0].Outcome, "approved", "The work moved to Done.", "Draft:done Review:done Done:current")
		check(*res[1].Outcome, "sent back", "The work moved to Draft.", "Draft:current Review:upcoming Done:upcoming")

		// Without the answer's ID nothing is shown, as it could be for another one.
		f.design("wi_4")
		f.say(f.card("wi_4", CreateGateCardRequest{}), "kaz", "user", GateCardOutcomeRejected, 0, "B", "no")
		shown(2)

		// The approval counts, but publishing fails and the item stays.
		f.add("wi_5", "ins_build", "b_work")
		f.must(f.move("wi_5", "b_submit"))
		f.svc.WithForges(domain.NewForgeRegistry())
		c = f.card("wi_5", CreateGateCardRequest{Channel: "build"})
		f.say(c, "kaz", "user", GateCardOutcomeApproved, 51, "A", "")
		f.at("wi_5", "b_visual")
		if f.decisions("wi_5", "b_visual") != 1 {
			t.Fatal("the approval was not recorded")
		}
		shown(2)
	})
}

// A card shows the step that its own approval leads to, and an item that went
// somewhere else shows that step.
func TestDecisionCardPath(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	chat := &resolvingChat{gateChat: f.chat}
	f.svc.WithChat(chat)
	w := f.item(t, "wi_1", "")
	post := func(options ...domain.GateCardOption) string {
		t.Helper()
		if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Options: options}); err != nil {
			t.Fatal(err)
		}
		return cardSteps(f.chat.questions[len(f.chat.questions)-1].Steps)
	}
	no := domain.GateCardOption{Label: "No", Action: domain.GateCardReject}
	if got := post(domain.GateCardOption{Label: "Later", Action: domain.GateCardApprove, TransitionID: "schedule"}, no); got != "Draft:done Kaz review:current Scheduled:upcoming" {
		t.Errorf("steps to a named transition = %s", got)
	}
	// As the approval itself: the first transition whose guard passes.
	if got := post(); got != "Draft:done Kaz review:current Published:upcoming" {
		t.Errorf("steps = %s", got)
	}
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", CallerID: "kaz", TransitionID: "schedule"}); err != nil {
		t.Fatal(err)
	}
	res := chat.resolutions()
	// The replaced card is withdrawn: no decision was made on it, so it has no outcome.
	if len(res) != 2 || !res[0].Withdrawn || res[0].Outcome != nil ||
		res[1].Withdrawn || res[1].Outcome == nil || cardSteps(res[1].Outcome.Steps) != "Draft:done Kaz review:done Scheduled:current" {
		b, _ := json.Marshal(res)
		t.Fatalf("resolutions = %s", b)
	}
}
