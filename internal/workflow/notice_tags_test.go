// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

func choice(on bool) *bool { return &on }

// A comment or review tags a person only when it names them or they asked for
// it, and always wakes the assigned agent.
func TestCommentNoticeMentions_Preferences(t *testing.T) {
	const byKaz = `{"requester":"kaz"}`
	for _, tc := range []struct {
		name, kind, fields, assignee, author, body string
		prefs                                      domain.NoticeMentions
		want                                       []string
	}{
		{name: "requester by default", fields: byKaz},
		{name: "assignee by default", assignee: "sub-kaz"},
		{name: "assigned agent", fields: byKaz, assignee: "flow-lead", want: []string{"flow-lead"}},
		{name: "requester opted in", fields: byKaz, prefs: domain.NoticeMentions{Comments: choice(true)}, want: []string{"kaz"}},
		{name: "requested_by opted in", fields: `{"requested_by":"@Kaz"}`, prefs: domain.NoticeMentions{Comments: choice(true)}, want: []string{"kaz"}},
		{name: "assignee opted in, tagged by username", assignee: "sub-kaz", prefs: domain.NoticeMentions{Comments: choice(true)}, want: []string{"kaz"}},
		{name: "opted in and assigned agent", fields: byKaz, assignee: "flow-lead", prefs: domain.NoticeMentions{Comments: choice(true)}, want: []string{"flow-lead", "kaz"}},
		{name: "opted in to another kind", fields: byKaz, prefs: domain.NoticeMentions{Reviews: choice(true), Status: choice(true)}},
		{name: "own comment", fields: byKaz, author: "kaz", prefs: domain.NoticeMentions{Comments: choice(true)}},
		{name: "own comment by subject", fields: byKaz, author: "sub-kaz", prefs: domain.NoticeMentions{Comments: choice(true)}},
		{name: "named, opted out", fields: byKaz, body: "@kaz decide", prefs: domain.NoticeMentions{Comments: choice(false)}, want: []string{"kaz"}},
		{name: "agent assigned, person opted out", fields: byKaz, assignee: "flow-lead", prefs: domain.NoticeMentions{Comments: choice(false)}, want: []string{"flow-lead"}},
		{name: "review by default", kind: domain.CommentKindReview, fields: byKaz},
		{name: "review opted in", kind: domain.CommentKindReview, fields: byKaz, prefs: domain.NoticeMentions{Reviews: choice(true)}, want: []string{"kaz"}},
		{name: "review, comments opted in", kind: domain.CommentKindReview, fields: byKaz, prefs: domain.NoticeMentions{Comments: choice(true)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newGateCardFixture(t)
			f.svc.WithPrincipals(testDirectory)
			w := f.item(t, "wi_1", cmpOr(tc.fields, `{}`))
			if _, err := f.store.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{AssignedAgentID: &tc.assignee}); err != nil {
				t.Fatal(err)
			}
			if err := f.store.SetNoticeMentions(ctx, "Kaz", tc.prefs); err != nil {
				t.Fatal(err)
			}
			_, notice, err := f.svc.CreateComment(ctx, CreateCommentRequest{
				WorkItemID: w.ID, AuthorPrincipal: cmpOr(tc.author, "flow-dev"), Body: cmpOr(tc.body, "Rebased"), Kind: tc.kind, NotifySharkfin: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(f.chat.notices) != 1 || !slices.Equal(f.chat.notices[0].Mentions, tc.want) || !slices.Equal(notice.Mentions, tc.want) {
				t.Fatalf("mentions = %v, notices = %+v, want %v", notice.Mentions, f.chat.notices, tc.want)
			}
		})
	}
}

// Configured handles stay unless a person turned the kind off; agents and
// unknown handles always stay.
func TestNoticeTags_Configured(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	f.svc.WithPrincipals(testDirectory)
	w := f.item(t, "wi_1", `{"requester":"kaz"}`)
	configured := []string{"flow-dev", "Kaz", "stranger"}
	check := func(name string, configured, want []string) {
		t.Helper()
		if got := f.svc.noticeTags(ctx, domain.NoticeStatus, w, configured); !slices.Equal(got, want) {
			t.Errorf("%s: tags = %v, want %v", name, got, want)
		}
	}
	set := func(who string, on bool) {
		t.Helper()
		if err := f.store.SetNoticeMentions(ctx, who, domain.NoticeMentions{Status: &on}); err != nil {
			t.Fatal(err)
		}
	}
	check("default", configured, configured)
	check("default, nothing configured", nil, nil)
	set("flow-dev", false) // an agent's preferences don't count
	set("stranger", false)
	set("kaz", false)
	check("off", configured, []string{"flow-dev", "stranger"})
	set("kaz", true)
	check("on", configured, configured) // once
	check("on, nothing configured", nil, []string{"kaz"})

	// Without a directory nobody is known to be a person.
	f.svc.WithPrincipals(nil)
	set("kaz", false)
	check("no directory", configured, configured)
}

// A status notice about an item tags its requester only when they asked for it.
func TestHumanAction_OutcomeNoticePreferences(t *testing.T) {
	for _, on := range []bool{true, false} {
		s := openHumanStore(t)
		svc, chat, w := humanActionItem(t, s, "", `{"requester":"kaz","notify_channel":"ops"}`)
		svc.WithPrincipals(testDirectory)
		if err := s.SetNoticeMentions(context.Background(), "kaz", domain.NoticeMentions{Status: &on}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.TransitionItem(context.Background(), TransitionRequest{WorkItemID: w.ID, TransitionID: "complete"}); err != nil {
			t.Fatal(err)
		}
		if on && (len(chat.notices) != 1 || !slices.Equal(chat.notices[0].Mentions, []string{"kaz"}) || !strings.HasPrefix(chat.notices[0].Content, "@kaz ")) {
			t.Errorf("on: notices = %+v, msgs = %v", chat.notices, chat.msgs)
		}
		if !on && (len(chat.notices) != 0 || len(chat.msgs) != 1) {
			t.Errorf("off: notices = %+v, msgs = %v", chat.notices, chat.msgs)
		}
	}
}

// A gate card tags its item's requester only when they asked for it, and never
// twice when it is also for them.
func TestGateCard_Preferences(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   *bool
		who  []string
		want string // prefix of the question
	}{
		{"default", nil, nil, "Approve?"},
		{"on", choice(true), nil, "@kaz Approve?"},
		{"on, responder", choice(true), []string{"Kaz"}, "Approve?"},
		{"off", choice(false), nil, "Approve?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newGateCardFixture(t)
			f.svc.WithPrincipals(testDirectory)
			w := f.item(t, "wi_1", `{"requester":"kaz"}`)
			if err := f.store.SetNoticeMentions(ctx, "kaz", domain.NoticeMentions{GateCards: tc.on}); err != nil {
				t.Fatal(err)
			}
			card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Question: "Approve?", Channel: "ops", For: tc.who})
			if err != nil {
				t.Fatal(err)
			}
			if len(f.chat.questions) != 1 || f.chat.questions[0].Question != tc.want || card.Question != "Approve?" {
				t.Errorf("questions = %+v, stored %q, want %q", f.chat.questions, card.Question, tc.want)
			}
		})
	}
}
