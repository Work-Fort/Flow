// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// attach adds a file to an item; its content is "<name>-bytes".
func (f *gateCardFixture) attach(t *testing.T, itemID, name, contentType string) *domain.WorkItemAttachment {
	t.Helper()
	body := name + "-bytes"
	a, err := f.svc.AddAttachment(context.Background(), AddAttachmentRequest{
		WorkItemID: itemID, Filename: name, ContentType: contentType, Body: strings.NewReader(body), Size: int64(len(body)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestCreateGateCard_Media(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	withTestMedia(t, f.svc, 4<<20)
	w := f.item(t, "wi_1", "")
	still := f.attach(t, w.ID, "still.png", "image/png")
	cut1 := f.attach(t, w.ID, "cut1.mp4", "video/mp4")
	cut2 := f.attach(t, w.ID, "cut2.mov", "video/quicktime")

	for name, tc := range map[string]struct {
		chat, item []string
		uploads    []string
		media      int // index of the upload that plays in the card, or -1
	}{
		"none":                  {nil, nil, nil, -1},
		"image":                 {nil, []string{still.ID}, []string{"still.png"}, -1},
		"video":                 {nil, []string{cut1.ID}, []string{"cut1.mp4"}, 0},
		"mixed":                 {nil, []string{still.ID, cut2.ID, cut1.ID}, []string{"still.png", "cut2.mov", "cut1.mp4"}, 1},
		"chat image, item clip": {[]string{"att_poster"}, []string{cut1.ID}, []string{"att_poster.png", "cut1.mp4"}, 1},
		"chat video first":      {[]string{"att_video"}, []string{cut1.ID}, []string{"att_video.mp4", "cut1.mp4"}, 0},
		"latest video":          {nil, []string{GateCardLatestVideo}, []string{"cut2.mov"}, 0},
		"named twice":           {nil, []string{cut2.ID, GateCardLatestVideo}, []string{"cut2.mov"}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f.chat.uploads = nil
			if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, AttachmentIDs: tc.chat, ItemAttachmentIDs: tc.item, Person: testPerson}); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, u := range f.chat.uploads {
				names = append(names, strings.Split(u, ":")[1])
			}
			q := f.chat.questions[len(f.chat.questions)-1]
			want := ""
			if tc.media >= 0 {
				want = q.AttachmentIDs[tc.media]
			}
			if !slices.Equal(names, tc.uploads) || len(q.AttachmentIDs) != len(tc.uploads) || q.MediaID != want {
				t.Fatalf("uploads = %v, question = %+v", names, q)
			}
		})
	}
	f.chat.uploads = nil
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, ItemAttachmentIDs: []string{cut1.ID}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.chat.uploads, []string{"show:cut1.mp4:cut1.mp4-bytes"}) {
		t.Fatalf("uploads = %v", f.chat.uploads)
	}
}

func TestCreateGateCard_ItemAttachmentErrors(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t)
	w := f.item(t, "wi_1", "")
	if _, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, ItemAttachmentIDs: []string{"att_x"}}); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("without a media store: %v", err)
	}
	withTestMedia(t, f.svc, 4<<20)
	still := f.attach(t, w.ID, "still.png", "image/png")
	foreign := f.attach(t, f.item(t, "wi_2", "").ID, "other.mp4", "video/mp4")
	gone := f.attach(t, w.ID, "gone.png", "image/png")
	if err := f.svc.media.Store.Delete(ctx, gone.StorageKey); err != nil {
		t.Fatal(err)
	}
	big, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: "big.bin",
		Body: strings.NewReader(strings.Repeat("x", 1<<20+1)), Size: 1<<20 + 1})
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		ids  []string
		want error
		text string
	}{
		"other item's":   {[]string{still.ID, foreign.ID}, domain.ErrValidation, "is not an attachment of wi_1"},
		"unknown":        {[]string{"att_none"}, domain.ErrValidation, "is not an attachment of wi_1"},
		"empty":          {[]string{" "}, domain.ErrValidation, "is not an attachment of wi_1"},
		"no video":       {[]string{GateCardLatestVideo}, domain.ErrValidation, "has no video"},
		"file missing":   {[]string{gone.ID}, domain.ErrValidation, "missing from the media store"},
		"too large":      {[]string{still.ID, big.ID}, ErrAttachmentTooLarge, "the limit is 1048576"},
		"more than fits": {slices.Repeat([]string{still.ID}, 11), domain.ErrValidation, "at most 10"},
	} {
		_, err := f.svc.CreateGateCard(ctx, CreateGateCardRequest{WorkItemID: w.ID, ItemAttachmentIDs: tc.ids})
		if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if len(f.chat.questions) != 0 || len(f.chat.uploads) != 0 {
		t.Fatalf("refused cards posted %v, uploaded %v", f.chat.questions, f.chat.uploads)
	}
}

func TestIsVideo(t *testing.T) {
	for _, tc := range []struct {
		ct, name string
		want     bool
	}{
		{"video/mp4", "x", true},
		{"Video/WebM; codecs=vp9", "x", true},
		{"application/octet-stream", "cut.MP4", true},
		{"", "cut.mov", true},
		{"", "cut.png", false},
		{"image/png", "cut.mp4", false},
	} {
		if got := isVideo(tc.ct, tc.name); got != tc.want {
			t.Errorf("isVideo(%q, %q) = %v", tc.ct, tc.name, got)
		}
	}
}

func TestRules_GateCardLatestVideo(t *testing.T) {
	ctx := context.Background()
	f := newGateCardFixture(t, domain.InstanceRule{
		Key: "ask-kaz", On: domain.TriggerItemEnteredStep, When: `step == "review"`,
		Do: []domain.RuleAction{{GateCard: &domain.RuleGateCard{
			ItemAttachmentIDs: []string{GateCardLatestVideo, "{{item.fields.stills}}"},
		}}},
	})
	withTestMedia(t, f.svc, 4<<20)
	for _, tc := range []struct {
		id     string
		files  []string
		size   int
		want   string // the upload, or empty for a failed run
		reason string
	}{
		{"wi_none", []string{"still.png"}, 5, "", "has no video"},
		{"wi_one", []string{"cut1.mp4", "still.png"}, 5, "cut1.mp4", ""},
		{"wi_several", []string{"cut1.mp4", "cut2.mp4", "still.png"}, 5, "cut2.mp4", ""},
		{"wi_big", []string{"cut1.mp4"}, 1<<20 + 1, "", "too large"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			// The fake numbers its messages by the questions asked, so keep them.
			f.chat.uploads = nil
			asked := len(f.chat.questions)
			w := &domain.WorkItem{ID: tc.id, InstanceID: f.inst.ID, Title: "Episode", CurrentStepID: "stp_draft", Priority: domain.PriorityNormal}
			if err := f.store.CreateWorkItem(ctx, w); err != nil {
				t.Fatal(err)
			}
			for _, name := range tc.files {
				if _, err := f.svc.AddAttachment(ctx, AddAttachmentRequest{WorkItemID: w.ID, Filename: name,
					ContentType: map[bool]string{true: "video/mp4", false: "image/png"}[strings.HasSuffix(name, ".mp4")],
					Body:        strings.NewReader(strings.Repeat("x", tc.size)), Size: int64(tc.size)}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.svc.TransitionItem(ctx, TransitionRequest{WorkItemID: w.ID, TransitionID: "tr_submit", ActorAgentID: "show-dev"}); err != nil {
				t.Fatal(err)
			}
			f.svc.WaitRules()
			runs, err := f.store.ListRuleRuns(ctx, f.inst.ID, 1)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs = %+v, %v", runs, err)
			}
			if tc.want == "" {
				if runs[0].Status != domain.RuleRunFailed || runs[0].Attempts != 1 || len(f.chat.questions) != asked {
					t.Fatalf("run = %+v, questions = %+v", runs[0], f.chat.questions)
				}
				if !strings.Contains(runs[0].Error, tc.reason) {
					t.Fatalf("run error = %q", runs[0].Error)
				}
				return
			}
			if runs[0].Status != domain.RuleRunSucceeded || len(f.chat.uploads) != 1 || !strings.Contains(f.chat.uploads[0], ":"+tc.want+":") ||
				len(f.chat.questions) != asked+1 || f.chat.questions[asked].MediaID != "att_flow_1" {
				t.Fatalf("run = %+v, uploads = %d, questions = %+v", runs[0], len(f.chat.uploads), f.chat.questions)
			}
		})
	}
}
