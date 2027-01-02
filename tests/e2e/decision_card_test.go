// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestDecisionCardJourney decides items from their cards in Sharkfin and in
// Flow, and checks that both show the same.
func TestDecisionCardJourney(t *testing.T) {
	env := harness.NewEnv(t)
	defer env.Cleanup(t)
	base := env.Daemon.BaseURL()
	leadToken := env.Daemon.SignJWT("usr-lead", "show-lead", "Show Lead", "user")
	lead := harness.NewClient(base, leadToken)
	kaz := harness.NewClient(base, env.Daemon.SignJWT("usr-kaz", "kaz", "Kaz", "user"))
	hook := harness.NewClient(base, env.Daemon.SignJWT("svc-sharkfin", "sharkfin", "Sharkfin", "service"))
	instID := seedReviewGate(t, lead, "journey", nil)

	post := func(wi string, body map[string]any) gateCardVM {
		t.Helper()
		var card gateCardVM
		if status, raw, err := lead.PostJSON("/v1/items/"+wi+"/gate-card", body, &card); err != nil || status != http.StatusCreated {
			t.Fatalf("gate card: status=%d err=%v body=%s", status, err, raw)
		}
		return card
	}
	question := func(c gateCardVM) harness.SharkfinQuestion {
		t.Helper()
		qs := env.Sharkfin.Questions()
		i := slices.IndexFunc(qs, func(q harness.SharkfinQuestion) bool { return q.ID == c.QuestionMessageID })
		if i < 0 {
			t.Fatalf("card %d was not posted", c.QuestionMessageID)
		}
		return qs[i]
	}
	deliver := func(payload map[string]any) {
		t.Helper()
		if status, body, err := hook.PostJSON("/v1/webhooks/sharkfin", payload, nil); err != nil || status != http.StatusNoContent {
			t.Fatalf("webhook: status=%d err=%v body=%s", status, err, body)
		}
	}
	say := func(c gateCardVM, who, kind, choice, note string) map[string]any {
		t.Helper()
		payload, err := env.Sharkfin.Answer(c.QuestionMessageID, who, kind, choice, note)
		if err != nil {
			t.Fatal(err)
		}
		deliver(payload)
		return payload
	}
	refused := func(c gateCardVM, who, choice, note, want string) {
		t.Helper()
		if _, err := env.Sharkfin.Answer(c.QuestionMessageID, who, "user", choice, note); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Fatalf("answer of %s: %v, want %s", who, err, want)
		}
	}
	shows := func(c gateCardVM, verb, detail string, states ...string) {
		t.Helper()
		o := question(c).Outcome
		if o == nil || o.Verb != verb || o.Detail != detail {
			t.Fatalf("outcome = %+v, want %s: %s", o, verb, detail)
		}
		var got []string
		for _, s := range o.Steps {
			got = append(got, s.Label+":"+s.State)
		}
		if !slices.Equal(got, states) {
			t.Fatalf("steps = %v, want %v", got, states)
		}
	}
	at := func(wi, step string) {
		t.Helper()
		if got := itemStep(t, lead, wi); got != step {
			t.Fatalf("item at %s, want %s", got, step)
		}
	}
	approved := []string{"Draft:done", "Kaz review:done", "Published:current"}
	sentBack := []string{"Draft:current", "Kaz review:upcoming", "Published:upcoming"}

	// Several pictures: all are on the card, the first one large.
	wi := submitToReview(t, lead, instID, nil)
	var pictures []string
	for _, name := range []string{"a.png", "b.png", "c.png"} {
		pictures = append(pictures, uploadToItem(t, base, leadToken, wi, name, "image/png", name).ID)
	}
	card := post(wi, map[string]any{"for": []string{"kaz", "show-lead"}, "item_attachment_ids": pictures})
	q := question(card)
	if len(q.AttachmentIDs) != 3 || q.Media != q.AttachmentIDs[0] {
		t.Fatalf("pictures = %v, large %q", q.AttachmentIDs, q.Media)
	}
	for i, up := range env.Sharkfin.Uploads() {
		if up.ID != q.AttachmentIDs[i] || up.Filename != []string{"a.png", "b.png", "c.png"}[i] {
			t.Fatalf("upload %d = %+v", i, up)
		}
	}

	// Sent back in Sharkfin, with the note it needs.
	refused(card, "stranger", "A", "", "403")
	refused(card, "kaz", "B", " ", "400")
	payload := say(card, "kaz", "user", "B", "Say it on a phone too")
	at(wi, "stp_draft")
	shows(card, "sent back", "The work moved to Draft.", sentBack...)
	if a := itemApprovals(t, lead, wi); len(a) != 1 || a[0].Decision != "rejected" || a[0].Comment != "Say it on a phone too" || a[0].AgentID != "kaz" {
		t.Fatalf("approvals = %+v", a)
	}
	// The same webhook again changes nothing.
	deliver(payload)
	if a := itemApprovals(t, lead, wi); len(a) != 1 {
		t.Fatalf("approvals = %+v", a)
	}

	// Who may answer the card but not pass the gate: nothing moves, nothing is shown.
	if status, body, err := lead.PostJSON("/v1/items/"+wi+"/transition", map[string]any{"transition_id": "trn_submit"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("submit: status=%d err=%v body=%s", status, err, body)
	}
	card = post(wi, map[string]any{"for": []string{"kaz", "show-lead"}})
	say(card, "show-lead", "agent", "A", "")
	at(wi, "stp_review")
	if o := question(card).Outcome; o != nil {
		t.Fatalf("a refused answer shows %+v", o)
	}

	// An agent whom the gate lets through approves, with a note.
	card = post(wi, map[string]any{"for": []string{"show-reviewer"}})
	say(card, "show-reviewer", "agent", "A", "Looks good")
	at(wi, "stp_published")
	shows(card, "approved", "The work moved to Published.", approved...)
	if a := itemApprovals(t, lead, wi); !slices.ContainsFunc(a, func(a approvalVM) bool { return a.Decision == "approved" && a.Comment == "Looks good" }) {
		t.Fatalf("approvals = %+v", a)
	}

	// Decided in Flow: the card shows it, and takes no more answers.
	wi = submitToReview(t, lead, instID, nil)
	card = post(wi, map[string]any{"for": []string{"kaz"}})
	if status, body, err := kaz.PostJSON("/v1/items/"+wi+"/reject", map[string]any{"comment": " "}, nil); err != nil || status != http.StatusBadRequest || !strings.Contains(string(body), "Say what should change") {
		t.Fatalf("reject without a note: status=%d err=%v body=%s", status, err, body)
	}
	at(wi, "stp_review")
	if status, body, err := kaz.PostJSON("/v1/items/"+wi+"/approve", map[string]any{}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("approve: status=%d err=%v body=%s", status, err, body)
	}
	shows(card, "approved", "The work moved to Published.", approved...)
	refused(card, "kaz", "B", "too late", "409")

	wi = submitToReview(t, lead, instID, nil)
	card = post(wi, map[string]any{})
	if status, body, err := kaz.PostJSON("/v1/items/"+wi+"/reject", map[string]any{"comment": "redo"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("reject: status=%d err=%v body=%s", status, err, body)
	}
	shows(card, "sent back", "The work moved to Draft.", sentBack...)
	// The first is the card that a newer one replaced: withdrawn, without an outcome.
	if res := env.Sharkfin.Resolutions(); len(res) != 3 || !res[0].Withdrawn || res[0].Outcome != nil ||
		res[1].Withdrawn || res[1].ResolvedBy != "kaz" || res[1].Source != "flow" || res[1].Outcome == nil ||
		res[2].Withdrawn || res[2].ResolvedBy != "kaz" || res[2].Source != "flow" || res[2].Outcome == nil {
		t.Fatalf("resolutions = %+v", res)
	}
}
