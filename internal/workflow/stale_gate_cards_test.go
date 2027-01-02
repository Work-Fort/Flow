// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// staleCardFixture is a pinnedFixture whose gate approves the item's content, with
// a chat that also closes cards.
type staleCardFixture struct {
	*pinnedFixture
	closing *resolvingChat
}

func newStaleCardFixture(t *testing.T, store domain.Store) *staleCardFixture {
	t.Helper()
	f := &staleCardFixture{pinnedFixture: newPinnedFixture(t, store, domain.ApprovalConfig{RequiredApprovers: 1, HumanOnly: true,
		Subject: &domain.GateSubjectConfig{Kind: domain.GateKindWorkItemContent}})}
	f.closing = &resolvingChat{gateChat: f.chat}
	f.svc.WithChat(f.closing)
	f.svc.handIns.retryDelays = []time.Duration{0, 0}
	f.design("wi_1")
	return f
}

func (f *staleCardFixture) edit(text string) {
	f.t.Helper()
	_, err := f.svc.EditWorkItem(f.t.Context(), "wi_1", &domain.WorkItemPatch{Description: &text}, "flow-lead")
	f.must(err)
}

// editUnseen changes the item in the store, as an edit that Flow has not dealt
// with yet when an answer comes.
func (f *staleCardFixture) editUnseen(text string) {
	f.t.Helper()
	w, err := f.store.GetWorkItem(f.t.Context(), "wi_1")
	f.must(err)
	w.Description = text
	f.must(f.store.UpdateWorkItem(f.t.Context(), w))
}

func (f *staleCardFixture) status(c *domain.GateCard) string {
	f.t.Helper()
	got, err := f.store.GetGateCardByMessageID(f.t.Context(), c.QuestionMessageID)
	f.must(err)
	return got.Status
}

// notices waits for the notices being posted and returns all of them.
func (f *staleCardFixture) notices() []domain.ChatNotice {
	f.svc.handIns.wg.Wait()
	f.chat.mu.Lock()
	defer f.chat.mu.Unlock()
	return slices.Clone(f.chat.notices)
}

func (f *staleCardFixture) wantNotice(n domain.ChatNotice, mentions []string, parts ...string) {
	f.t.Helper()
	if n.Channel != "design" || n.IdempotencyKey == "" || !slices.Equal(n.Mentions, mentions) {
		f.t.Fatalf("notice = %+v, want mentions %v", n, mentions)
	}
	for _, p := range parts {
		if !strings.Contains(n.Content, p) {
			f.t.Fatalf("notice %q lacks %q", n.Content, p)
		}
	}
}

// Every edit of the content withdraws the open card once, in Flow and in chat.
func TestEditWithdrawsContentPinnedCard(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		ctx := t.Context()
		_, err := f.svc.EditWorkItem(ctx, "wi_1", &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"requester": json.RawMessage(`"flow-lead"`)}}, "flow-lead")
		f.must(err)
		var att *domain.WorkItemAttachment
		edits := map[string]func(){
			"description": func() { f.edit("second") },
			"attachment added": func() {
				var err error
				att, err = f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: "wi_1", Filename: "a.txt", Body: strings.NewReader("a"), Size: 1, CreatedBy: "flow-lead"})
				f.must(err)
			},
			"attachment deleted": func() { f.must(f.svc.DeleteAttachment(ctx, "wi_1", att.ID, "flow-lead")) },
		}
		for i, name := range []string{"description", "attachment added", "attachment deleted"} {
			card := f.card("wi_1", CreateGateCardRequest{})
			edits[name]()
			if got := f.status(card); got != domain.GateCardSuperseded {
				t.Fatalf("%s: card is %s", name, got)
			}
			want := domain.ChatQuestionResolution{Channel: "design", Seq: card.QuestionSeq, MessageID: card.QuestionMessageID,
				Summary: "Item edited after card was posted", ResolvedBy: "flow-lead", Silent: true, Withdrawn: true, Source: GateCardSourceFlow}
			if res := f.closing.resolutions(); len(res) != i+1 || !reflect.DeepEqual(res[i], want) {
				t.Fatalf("%s: resolutions = %+v, want last %+v", name, res, want)
			}
			ns := f.notices()
			if len(ns) != i+1 {
				t.Fatalf("%s: notices = %+v", name, ns)
			}
			f.wantNotice(ns[i], []string{"flow-lead"}, "wi_1", fmt.Sprintf("#design#%d", card.QuestionSeq), "withdrawn", "new gate card is needed")
			if got := f.audited(domain.AuditEventGateCardWithdrawn); got != i+1 {
				t.Fatalf("%s: %d audit events", name, got)
			}
		}
		// Without an open card, nobody is told again.
		f.edit("third")
		if n := len(f.notices()); n != 3 {
			t.Fatalf("%d notices after an edit without a card", n)
		}
		// An edit that leaves the content alone keeps the card.
		card, title := f.card("wi_1", CreateGateCardRequest{}), "New title"
		_, err = f.svc.EditWorkItem(ctx, "wi_1", &domain.WorkItemPatch{Title: &title, FieldsPatch: map[string]json.RawMessage{"note": json.RawMessage(`"x"`)}}, "flow-lead")
		f.must(err)
		if got := f.status(card); got != domain.GateCardOpen || len(f.closing.resolutions()) != 3 || len(f.notices()) != 3 {
			t.Fatalf("card is %s after an edit of the title", got)
		}
		f.answer(card, "kaz", "user", GateCardOutcomeApproved, approveOnly, "")
		f.at("wi_1", "d_done")
	})
}

// An answer that reaches an open card before Flow dealt with the edit is refused
// with a notice, and the card is closed.
func TestAnswerRacingEditTellsResponder(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		card := f.card("wi_1", CreateGateCardRequest{})
		f.editUnseen("second")
		// Someone who may not answer changes nothing and is told nothing.
		f.granted = map[string]bool{"kaz": true}
		f.answer(card, "ann", "user", GateCardOutcomeDenied, approveOnly, "")
		if f.status(card) != domain.GateCardOpen || len(f.notices()) != 0 {
			t.Fatal("a refused responder withdrew the card")
		}
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
		f.at("wi_1", "d_gate")
		if f.decisions("wi_1", "d_gate") != 0 || f.status(card) != domain.GateCardSuperseded {
			t.Fatalf("card is %s", f.status(card))
		}
		if res := f.closing.resolutions(); len(res) != 1 || !res[0].Withdrawn || !res[0].Silent || res[0].MessageID != card.QuestionMessageID {
			t.Fatalf("resolutions = %+v", res)
		}
		ns := f.notices()
		if len(ns) != 1 {
			t.Fatalf("notices = %+v", ns)
		}
		f.wantNotice(ns[0], []string{"kaz", "ann"}, fmt.Sprintf("#design#%d", card.QuestionSeq), "was not applied", "wi_1", "changed after", "new gate card is needed")
		if got := f.audited(domain.AuditEventGateCardDenied); got != 2 {
			t.Fatalf("%d denials audited", got)
		}
		// A fresh card works.
		f.answer(f.card("wi_1", CreateGateCardRequest{}), "kaz", "user", GateCardOutcomeApproved, approveOnly, "")
		f.at("wi_1", "d_done")
	})
}

// A click that was on its way while the edit withdrew the card is not lost either.
func TestAnswerToWithdrawnCardTellsResponder(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		original, err := store.GetWorkItem(t.Context(), "wi_1")
		f.must(err)
		card := f.card("wi_1", CreateGateCardRequest{})
		f.edit("second")
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, nil, "please change it") // notes too
		ns := f.notices()
		if len(ns) != 3 {
			t.Fatalf("notices = %+v", ns)
		}
		told := 0
		for _, n := range ns {
			if strings.Contains(n.Content, "was not applied") {
				f.wantNotice(n, []string{"kaz", "ann"}, "The answer from kaz", "new gate card is needed")
				told++
			}
		}
		if told != 2 {
			t.Fatalf("%d answers got a notice, want 2: %+v", told, ns)
		}
		// Sharkfin delivering an answer again tells nobody again.
		f.reply--
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, nil, "please change it")
		if n := len(f.notices()); n != 3 {
			t.Fatalf("%d notices after a repeated delivery", n)
		}
		// With a newer card, the notice points to it.
		newer := f.card("wi_1", CreateGateCardRequest{})
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
		ns = f.notices()
		f.wantNotice(ns[len(ns)-1], []string{"kaz", "ann"}, fmt.Sprintf("Answer gate card #design#%d instead", newer.QuestionSeq))
		// An edit that restores the content does not revive the old card.
		f.edit(original.Description)
		f.answer(card, "kaz", "user", GateCardOutcomeDenied, approveOnly, "")
		f.at("wi_1", "d_gate")
		if n := len(f.notices()); n != 6 { // newer was withdrawn, and the answer refused
			t.Fatalf("%d notices, want 6", n)
		}
		// A card replaced by one for the same content stays quiet.
		a := f.card("wi_1", CreateGateCardRequest{})
		f.card("wi_1", CreateGateCardRequest{})
		f.answer(a, "kaz", "user", GateCardOutcomeStale, approveOnly, "")
		if n := len(f.notices()); n != 6 {
			t.Fatalf("%d notices after an answer to a replaced card", n)
		}
	})
}

// An approval in Flow that is the first to see the edit withdraws the card too.
func TestApprovalSeeingEditWithdrawsCard(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		card := f.card("wi_1", CreateGateCardRequest{})
		f.editUnseen("second")
		if err := f.approve("wi_1", personCaller("kaz"), card.SubjectDigest); !errors.Is(err, domain.ErrGateSubjectMismatch) {
			t.Fatalf("approval of the old content: %v", err)
		}
		if f.status(card) != domain.GateCardSuperseded || len(f.closing.resolutions()) != 1 || len(f.notices()) != 1 {
			t.Fatalf("card is %s, resolutions = %+v", f.status(card), f.closing.resolutions())
		}
	})
}

// The edit cannot withdraw a card that is not stored yet.
func TestEditWhileCardIsPosted(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		f.svc.WithChat(&movingChat{resolvingChat: f.closing, move: func() { f.edit("second") }})
		card := f.card("wi_1", CreateGateCardRequest{Actor: "flow-lead"})
		if card.Status != domain.GateCardSuperseded || len(f.closing.resolutions()) != 1 || len(f.notices()) != 1 {
			t.Fatalf("card = %+v, resolutions = %+v", card, f.closing.resolutions())
		}
	})
}

// Chat being down hides neither: the card is superseded, the failure is audited
// and the notice is tried again.
func TestWithdrawCardWhileChatFails(t *testing.T) {
	onBothStores(t, func(t *testing.T, store domain.Store) {
		f := newStaleCardFixture(t, store)
		card := f.card("wi_1", CreateGateCardRequest{})
		f.closing.resolveE = errors.New("sharkfin down")
		failures := 2
		f.chat.postErr = func(domain.ChatNotice) error {
			if failures > 0 {
				failures--
				return errors.New("sharkfin down")
			}
			return nil
		}
		f.edit("second")
		if f.status(card) != domain.GateCardSuperseded || len(f.notices()) != 1 {
			t.Fatalf("card is %s, notices = %+v", f.status(card), f.notices())
		}
		evs, err := store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(domain.AuditEventGateCardWithdrawn)})
		f.must(err)
		if len(evs) != 1 || !strings.Contains(string(evs[0].Payload), "sharkfin down") {
			t.Fatalf("audit = %+v", evs)
		}
	})
}
