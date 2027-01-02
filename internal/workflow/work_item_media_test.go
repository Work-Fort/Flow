// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

// resolvingChat is a gate chat that also closes question cards.
type resolvingChat struct {
	*gateChat
	rmu      sync.Mutex
	resolved []domain.ChatQuestionResolution
	resolveE error
}

func (c *resolvingChat) ResolveQuestion(_ context.Context, r domain.ChatQuestionResolution) error {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	c.resolved = append(c.resolved, r)
	return c.resolveE
}

func (c *resolvingChat) resolutions() []domain.ChatQuestionResolution {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	return slices.Clone(c.resolved)
}

func withTestMedia(t *testing.T, svc *Service, max int64) {
	t.Helper()
	store, err := media.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := media.NewSigner([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	svc.WithMedia(MediaConfig{Store: store, Signer: signer, MaxUploadBytes: max})
}

func TestAttachments(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	if _, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Body: strings.NewReader("x"), Size: 1}); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("without media: %v", err)
	}
	withTestMedia(t, f.svc, 64)

	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 8)...)
	a, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "../shots/frame.png", Body: bytes.NewReader(png), Size: -1, CreatedBy: "kaz"})
	if err != nil {
		t.Fatal(err)
	}
	if a.Filename != "frame.png" || a.ContentType != "image/png" || a.SizeBytes != int64(len(png)) || a.Source != domain.AttachmentSourceUpload ||
		a.StorageKey != w.ID+"/"+a.ID || !strings.HasPrefix(a.ID, "att_") {
		t.Fatalf("attachment = %+v", a)
	}
	if _, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "big.bin", Body: bytes.NewReader(make([]byte, 65)), Size: -1}); !errors.Is(err, ErrAttachmentTooLarge) {
		t.Fatalf("too large (unknown size): %v", err)
	}
	if _, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "big.bin", Body: bytes.NewReader(make([]byte, 65)), Size: 65}); !errors.Is(err, ErrAttachmentTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: "wi_none", Filename: "x", Body: strings.NewReader("x"), Size: 1}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing item: %v", err)
	}

	// A copy of a Sharkfin attachment, of unknown size.
	sf, err := f.svc.AttachSharkfinAttachment(ctx, w.ID, "att_sf_stream", "kaz", testPerson)
	if err != nil {
		t.Fatal(err)
	}
	if sf.Source != domain.AttachmentSourceSharkfin || sf.SharkfinAttachmentID != "att_sf_stream" || sf.Filename != "att_sf_stream.png" ||
		sf.SizeBytes != int64(len("data-att_sf_stream")) {
		t.Fatalf("sharkfin copy = %+v", sf)
	}
	if _, err := f.svc.AttachSharkfinAttachment(ctx, w.ID, "att_missing", "kaz", testPerson); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("unreadable sharkfin attachment: %v", err)
	}

	list, err := f.svc.ListAttachments(ctx, w.ID)
	if err != nil || len(list) != 2 || list[0].ID != a.ID || list[1].ID != sf.ID {
		t.Fatalf("list = %v, %v", list, err)
	}

	// Signed URLs resolve to the object; tampering does not.
	raw, exp := f.svc.AttachmentURL(a, time.Minute, "")
	if time.Until(exp) > time.Minute+time.Second || !strings.HasPrefix(raw, "/media/"+a.ID+"?") {
		t.Fatalf("url = %q, %v", raw, exp)
	}
	u, _ := url.Parse(raw)
	store, obj, err := f.svc.MediaObject(ctx, a.ID, u.Query().Get("exp"), u.Query().Get("sig"), "")
	if err != nil || obj.Key != a.StorageKey || obj.Filename != "frame.png" || obj.ContentType != "image/png" {
		t.Fatalf("media object = %+v, %v", obj, err)
	}
	rc, err := store.Open(ctx, obj.Key)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, png) {
		t.Fatalf("stored = %q", got)
	}
	if _, _, err := f.svc.MediaObject(ctx, sf.ID, u.Query().Get("exp"), u.Query().Get("sig"), ""); !errors.Is(err, media.ErrBadSignature) {
		t.Fatalf("other attachment: %v", err)
	}

	if _, err := f.svc.GetAttachment(ctx, "wi_other", a.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("attachment of another item: %v", err)
	}
	if err := f.svc.DeleteAttachment(ctx, w.ID, a.ID, "dev"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ctx, obj.Key); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("bytes kept after delete: %v", err)
	}
	if _, _, err := f.svc.MediaObject(ctx, a.ID, u.Query().Get("exp"), u.Query().Get("sig"), ""); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("deleted attachment: %v", err)
	}
}

func TestComments(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	withTestMedia(t, f.svc, 1<<20)
	w := f.item(t, "wi_1", `{"requester":"flow-lead"}`)
	w.AssignedAgentID = "flow-dev"
	if err := f.store.UpdateWorkItem(ctx, w); err != nil {
		t.Fatal(err)
	}
	att, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "a.txt", Body: strings.NewReader("hi"), Size: 2})
	if err != nil {
		t.Fatal(err)
	}

	if _, _, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("empty comment: %v", err)
	}
	if _, _, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "x", AttachmentIDs: []string{"att_nope"}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("foreign attachment: %v", err)
	}
	if _, _, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "x", Kind: "rant"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad kind: %v", err)
	}

	// Without a gate card the notice goes to the instance's notify channel.
	c, notice, err := f.svc.CreateComment(ctx, CreateCommentRequest{
		WorkItemID: w.ID, AuthorPrincipal: "kaz", AuthorDisplayName: "Kaz",
		Body: "Audio pops at 0:42, @ShowRunner-Lead and @flow-dev. Mail me@kaz.codes, ping @kaz.", AttachmentIDs: []string{att.ID},
		NotifySharkfin: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != domain.CommentKindComment || !slices.Equal(c.AttachmentIDs, []string{att.ID}) {
		t.Fatalf("comment = %+v", c)
	}
	wantMentions := []string{"flow-dev", "showrunner-lead"}
	if notice == nil || c.SharkfinChannel != "show" || c.SharkfinMessageID != notice.MessageID || notice.MessageID == 0 {
		t.Fatalf("recorded message = %q %d, notice = %+v", c.SharkfinChannel, c.SharkfinMessageID, notice)
	}
	if notice.Channel != "show" || !slices.Equal(notice.Mentions, wantMentions) || notice.Error != "" {
		t.Fatalf("notice = %+v", notice)
	}
	notices := f.chat.notices
	if len(notices) != 1 || !slices.Equal(notices[0].Mentions, wantMentions) || !strings.Contains(notices[0].Content, w.ID) ||
		!strings.Contains(notices[0].Content, "Audio pops") || !strings.Contains(notices[0].Content, "`kaz` commented") || notices[0].IdempotencyKey == "" {
		t.Fatalf("chat notices = %+v", notices)
	}

	// With a gate card, the notice goes to the card's channel.
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Channel: "review-room"}); err != nil {
		t.Fatal(err)
	}
	_, notice, err = f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "flow-lead", Body: "ack", Kind: domain.CommentKindReview, NotifySharkfin: true})
	if err != nil {
		t.Fatal(err)
	}
	notice2 := notice
	if notice.Channel != "review-room" || !slices.Equal(notice.Mentions, []string{"flow-dev"}) {
		t.Fatalf("gate card notice = %+v", notice)
	}
	if l := f.svc.SharkfinLink(ctx, w); l == nil || l.Channel != "review-room" || l.Seq != 11 || l.Source != "gate_card" {
		t.Fatalf("link = %+v", l)
	}
	// Without notify_sharkfin, nothing is posted.
	before := len(f.chat.notices)
	if _, notice, err = f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "quiet"}); err != nil || notice != nil {
		t.Fatalf("quiet comment: %v, %v", notice, err)
	}
	if len(f.chat.notices) != before {
		t.Fatal("quiet comment was posted")
	}

	// Only the author edits; the author or an admin deletes.
	body := "Audio fixed"
	if _, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: w.ID, CommentID: c.ID, Body: &body, Caller: "flow-lead"}); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("edit by another: %v", err)
	}
	edited, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: w.ID, CommentID: c.ID, Body: &body, Caller: "@Kaz"})
	if err != nil || edited.Body != body || edited.EditedAt == nil {
		t.Fatalf("edit = %+v, %v", edited, err)
	}
	if _, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: "wi_other", CommentID: c.ID, Body: &body, Caller: "kaz"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("edit via another item: %v", err)
	}
	if _, err := f.svc.DeleteComment(ctx, w.ID, c.ID, "flow-lead", false); !errors.Is(err, domain.ErrPermissionDenied) {
		t.Fatalf("delete by another: %v", err)
	}
	del, err := f.svc.DeleteComment(ctx, w.ID, c.ID, "flow-lead", true)
	if err != nil || del.DeletedAt == nil {
		t.Fatalf("admin delete = %+v, %v", del, err)
	}
	if again, err := f.svc.DeleteComment(ctx, w.ID, c.ID, "kaz", false); err != nil || !again.DeletedAt.Equal(*del.DeletedAt) {
		t.Fatalf("delete again = %+v, %v", again, err)
	}
	if _, err := f.svc.UpdateComment(ctx, UpdateCommentRequest{WorkItemID: w.ID, CommentID: c.ID, Body: &body, Caller: "kaz"}); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("edit deleted: %v", err)
	}
	list, err := f.svc.ListComments(ctx, w.ID)
	if err != nil || len(list) != 3 || list[0].ID != c.ID || list[0].DeletedAt == nil {
		t.Fatalf("list = %v, %v", list, err)
	}
	// Each comment keeps its own message, also after an edit; a quiet one has none.
	for i, want := range []struct {
		channel string
		id      int64
	}{{"show", c.SharkfinMessageID}, {"review-room", notice2.MessageID}, {"", 0}} {
		if list[i].SharkfinChannel != want.channel || list[i].SharkfinMessageID != want.id {
			t.Errorf("comment %d: message = %q %d, want %q %d", i, list[i].SharkfinChannel, list[i].SharkfinMessageID, want.channel, want.id)
		}
	}
	// A notice that failed leaves no link.
	f.chat.postErr = func(domain.ChatNotice) error { return errors.New("chat unavailable") }
	lost, notice, err := f.svc.CreateComment(ctx, CreateCommentRequest{WorkItemID: w.ID, AuthorPrincipal: "kaz", Body: "lost", NotifySharkfin: true})
	if err != nil || notice.Error == "" || lost.SharkfinMessageID != 0 || lost.SharkfinChannel != "" {
		t.Fatalf("failed notice = %+v, comment = %+v, %v", notice, lost, err)
	}
}

// Being the requester pings nobody; quoted and cut-off handles neither ping
// nor look like mentions in the notice.
func TestCommentNoticeMentions(t *testing.T) {
	pad := strings.Repeat("x", maxCommentNotice-6)
	for _, tc := range []struct {
		name, kind, body string
		want             []string
		wantText         string // in the notice
	}{
		{"comment", "", "Rebase please", nil, "> Rebase please"},
		{"review", domain.CommentKindReview, "Looks good", nil, "> Looks good"},
		{"hand-in report", domain.CommentKindSystem, "## Hand-in report", nil, "> ## Hand-in report"},
		{"explicit", "", "Please decide, @kazw", []string{"kazw"}, "decide, @kazw"},
		{"quoted", "", "> @kazw wrote this\n\nDone, @flow-lead", []string{"flow-lead"}, "wrote this\n>\n> Done, @flow-lead"},
		{"quoted and explicit", "", "> @kazw wrote this\n\n@kazw done", []string{"kazw"}, "@kazw done"},
		{"cut handle", "", pad + " @kazw-agent", []string{"kazw-agent"}, "@\u200bkazw…"},
		{"cut npm scope", "", pad + " @kazw/auth", nil, "@\u200bkazw…"},
		{"cut inline code", "", pad[1:] + " `@kazw x`", nil, "`@\u200bkazw…"},
		{"italic quoted", "", "> _@kazw_ and @x_@kazw\n\nDone", nil, "> > _@\u200bkazw_ and @\u200bx_@\u200bkazw"},
		{"email", "", "Mail me@kaz.codes", nil, "> Mail me@kaz.codes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGateCardFixture(t)
			w := f.item(t, "wi_1", `{"requester":"kazw","on_behalf_of":"kazw"}`)
			_, notice, err := f.svc.CreateComment(context.Background(), CreateCommentRequest{
				WorkItemID: w.ID, AuthorPrincipal: "flow-dev", Body: tc.body, Kind: tc.kind, NotifySharkfin: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(notice.Mentions, tc.want) || len(f.chat.notices) != 1 || !slices.Equal(f.chat.notices[0].Mentions, tc.want) {
				t.Fatalf("mentions = %v, notices = %+v", notice.Mentions, f.chat.notices)
			}
			text := f.chat.notices[0].Content
			if !strings.Contains(text, tc.wantText) {
				t.Errorf("notice %q lacks %q", text, tc.wantText)
			}
			for _, h := range bodyMentions(strings.ReplaceAll(text, "\n> ", "\n")) {
				if !slices.Contains(tc.want, h) {
					t.Errorf("stray @%s in notice %q", h, text)
				}
			}
		})
	}
}

// postedComment returns the notice that a comment of flow-dev is posted as.
func postedComment(t *testing.T, body string, attach bool) domain.ChatNotice {
	t.Helper()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	c := &domain.WorkItemComment{ID: "cmt_1", WorkItemID: w.ID, AuthorPrincipal: "flow-dev", Body: body}
	if attach {
		c.AttachmentIDs = []string{"att_1", "att_2"}
	}
	f.svc.notifyComment(context.Background(), w, c)
	if len(f.chat.notices) != 1 {
		t.Fatalf("notices = %+v", f.chat.notices)
	}
	return f.chat.notices[0]
}

func TestCommentNoticeKeepsLines(t *testing.T) {
	long := strings.Repeat("word ", 120) + "end"
	got := postedComment(t, "Fix these, @flow-lead:\r\n\r\n- one\u202e\x07\n  - two\n\n```go\n\tx := \"@kazw\"\n```\n> @kazw asked\n\n"+long, true)
	want := ":\n> Fix these, @flow-lead:\n>\n> - one\n>   - two\n>\n> ```go\n> \tx := \"@\u200bkazw\"\n> ```\n> > @\u200bkazw asked\n>\n> " +
		long + "\n📎 2 attachment(s)"
	if !strings.HasSuffix(got.Content, want) {
		t.Errorf("notice = %q, want suffix %q", got.Content, want)
	}
	if !slices.Equal(got.Mentions, []string{"flow-lead"}) {
		t.Errorf("mentions = %v", got.Mentions)
	}
	if got.IdempotencyKey != noticeKey("comment:cmt_1", got.Channel) {
		t.Errorf("idempotency key = %q", got.IdempotencyKey)
	}
}

func TestCommentNoticeTruncates(t *testing.T) {
	const note = "\n\n(truncated)"
	// A body of exactly the cap is posted whole.
	full := strings.Repeat("x", maxCommentNotice)
	if got := postedComment(t, full, false).Content; !strings.HasSuffix(got, "\n> "+full) {
		t.Errorf("a comment of the cap's length was changed: ends %q", got[len(got)-80:])
	}
	for name, body := range map[string]string{
		"prose":       strings.Repeat("x", maxCommentBody),
		"multi-byte":  strings.Repeat("é", maxCommentBody/2),
		"handles":     strings.Repeat("> @a\n", maxCommentBody/5),
		"short lines": strings.Repeat("x\n", maxCommentBody/2),
	} {
		t.Run(name, func(t *testing.T) {
			got := postedComment(t, body, true).Content
			if !strings.HasSuffix(got, "…"+note+"\n📎 2 attachment(s)") {
				t.Errorf("notice ends %q", got[len(got)-120:])
			}
			// Quote marks and defused handles add to the cap, but never much.
			if !utf8.ValidString(got) || len(got) > 4*maxCommentNotice {
				t.Errorf("notice is %d bytes, valid UTF-8: %v", len(got), utf8.ValidString(got))
			}
		})
	}
}

func TestBodyMentionsSkipsQuotes(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{"> @kazw said so", nil},
		{">@kazw", nil},
		{"  > > @kazw", nil},
		{"- item\n    > @kazw", nil},
		{"> @kazw\n\n@flow please", []string{"flow"}},
		{"> ```\n@flow", []string{"flow"}},
		{"a > b @flow", []string{"flow"}},
	} {
		if got := bodyMentions(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("bodyMentions(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestSharkfinLink_Fields(t *testing.T) {
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", `{"sharkfin_channel":"#flow","sharkfin_seq":42}`)
	l := f.svc.SharkfinLink(context.Background(), w)
	if l == nil || l.Channel != "flow" || l.Seq != 42 || l.Source != "fields" {
		t.Fatalf("link = %+v", l)
	}
	if l := f.svc.SharkfinLink(context.Background(), &domain.WorkItem{ID: "wi_none"}); l != nil {
		t.Fatalf("unlinked = %+v", l)
	}
}

func TestBodyMentions(t *testing.T) {
	got := bodyMentions("@a hi @B_c, not mail@x.io or path/@y, (@z) @a again @end.")
	if want := []string{"a", "b_c", "z", "end"}; !slices.Equal(got, want) {
		t.Fatalf("mentions = %v, want %v", got, want)
	}
}

func TestBodyMentionsSkipsScopesAndCode(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{"uses @workfort/auth now", nil},
		{"ask `@flow` or ``x @hive y``", nil},
		{"see\n```sh\nnpm i @scope\n@flow\n```\nthen @combine", []string{"combine"}},
		{"~~~\n@flow\n~~~", nil},
		{"hi @flow, and @nexus/x", []string{"flow"}},
		{"unclosed ` @flow", []string{"flow"}},
	} {
		if got := bodyMentions(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("bodyMentions(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestBodyMentionsSkipsEmailAddresses(t *testing.T) {
	for _, tc := range []struct {
		body string
		want []string
	}{
		{"by …@users.noreply.invalid", nil},
		{"…@flow", nil},
		{"me@kaz.codes", nil},
		{"<x@users.noreply.invalid>", nil},
		{"<@users.noreply.invalid>.", nil},
		{"josé@flow", nil},
		{"jose\u0301@flow", nil},
		{"名@flow", nil},
		{"٣@flow", nil},
		{"(@flow)", []string{"flow"}},
		{"ask @flow.", []string{"flow"}},
		{"“@flow” — @agent-v1.2", []string{"flow", "agent-v1.2"}},
	} {
		if got := bodyMentions(tc.body); !slices.Equal(got, tc.want) {
			t.Errorf("bodyMentions(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestGateCardClosedWhenDecidedInFlow(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	chat := &resolvingChat{gateChat: f.chat}
	f.svc.WithChat(chat)

	// Approved in Flow: the open card is closed in chat and in Flow.
	w := f.item(t, "wi_1", "")
	card, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, Options: []domain.GateCardOption{
		{Label: "Publish", Action: domain.GateCardApprove, TransitionID: "publish"},
		{Label: "Schedule", Action: domain.GateCardApprove, TransitionID: "schedule"},
		{Label: "Rework", Action: domain.GateCardReject},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.ApproveItem(ctx, ApproveRequest{WorkItemID: w.ID, AgentID: "kaz", CallerID: "kaz", TransitionID: "schedule"}); err != nil {
		t.Fatal(err)
	}
	res := chat.resolutions()
	if len(res) != 1 {
		t.Fatalf("resolutions = %+v", res)
	}
	r := res[0]
	if r.Channel != "show" || r.Seq != card.QuestionSeq || r.MessageID != card.QuestionMessageID || r.Source != GateCardSourceFlow ||
		!r.Silent || r.ResolvedBy != "kaz" || !slices.Equal(r.Choices, []string{"B"}) || !strings.Contains(r.Summary, "Approved in Flow by @kaz") ||
		!strings.Contains(r.Summary, "Scheduled") {
		t.Fatalf("resolution = %+v", r)
	}
	cards, _ := f.store.ListGateCardsByWorkItem(ctx, w.ID)
	if cards[0].Status != domain.GateCardResolved || cards[0].ResolvedBy != "kaz" {
		t.Fatalf("card = %+v", cards[0])
	}
	if evs := f.audits(t, domain.AuditEventGateCardResolved); len(evs) != 1 || !strings.Contains(string(evs[0].Payload), `"source":"flow"`) {
		t.Fatalf("audits = %+v", evs)
	}

	// Rejected in Flow, and chat fails: the card still closes in Flow.
	chat.resolveE = errors.New("sharkfin down")
	w2 := f.item(t, "wi_2", "")
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w2.ID, Options: []domain.GateCardOption{
		{Label: "Publish", Action: domain.GateCardApprove}, {Label: "Rework", Action: domain.GateCardReject},
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RejectItem(ctx, RejectRequest{WorkItemID: w2.ID, AgentID: "kaz", CallerID: "kaz", Comment: "redo"}); err != nil {
		t.Fatal(err)
	}
	res = chat.resolutions()
	if len(res) != 2 || !slices.Equal(res[1].Choices, []string{"B"}) || !strings.HasPrefix(res[1].Summary, "Rejected in Flow") {
		t.Fatalf("resolutions = %+v", res)
	}
	cards, _ = f.store.ListGateCardsByWorkItem(ctx, w2.ID)
	if cards[0].Status != domain.GateCardResolved {
		t.Fatalf("card after failed chat close = %+v", cards[0])
	}
	chat.resolveE = nil

	// Answered in chat: the answer resolves the card; Flow does not close
	// it again.
	w3 := f.item(t, "wi_3", "")
	c3, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w3.ID})
	if err != nil {
		t.Fatal(err)
	}
	outcome, err := f.svc.AnswerGateCard(ctx, GateCardAnswer{QuestionMessageID: c3.QuestionMessageID, ReplyMessageID: 9001, Responder: "kaz", SelectedIDs: []string{"A"}})
	if err != nil || outcome != GateCardOutcomeApproved {
		t.Fatalf("answer = %s, %v", outcome, err)
	}
	if res := chat.resolutions(); len(res) != 2 {
		t.Fatalf("answered card closed from Flow: %+v", res[2:])
	}
	cards, _ = f.store.ListGateCardsByWorkItem(ctx, w3.ID)
	if cards[0].Status != domain.GateCardResolved || cards[0].ResolvedReplyMessageID != 9001 {
		t.Fatalf("answered card = %+v", cards[0])
	}
}
