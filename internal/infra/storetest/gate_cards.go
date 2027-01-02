// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunGateCards runs the GateCardStore contract tests.
func RunGateCards(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetGateCardByMessageID(ctx, 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing card: %v", err)
	}
	opts := []domain.GateCardOption{
		{ID: "A", Label: "Approve", Action: domain.GateCardApprove, TransitionID: "trn_ok", AttachmentID: "att_1"},
		{ID: "B", Label: "Reject", Action: domain.GateCardReject},
	}
	c1 := &domain.GateCard{ID: "gc_1", WorkItemID: "wi_1", InstanceID: "ins_1", StepID: "stp_gate", Channel: "review",
		QuestionMessageID: 101, QuestionSeq: 7, Question: "Ship it?", Options: opts, AllowOther: true,
		OtherAction: domain.GateCardReject, AllowedResponders: []string{"kaz"},
		SubjectID: "gsb_1", SubjectDigest: "sha256:abc", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	must(t, s.CreateGateCard(ctx, c1))
	if err := s.CreateGateCard(ctx, &domain.GateCard{ID: "gc_dup", WorkItemID: "wi_1", InstanceID: "ins_1", StepID: "stp_gate",
		Channel: "review", QuestionMessageID: 101, Options: opts}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate message: %v", err)
	}
	got, err := s.GetGateCardByMessageID(ctx, 101)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "gc_1" || got.Status != domain.GateCardOpen || got.QuestionSeq != 7 || got.Question != "Ship it?" || !got.AllowOther ||
		got.OtherAction != domain.GateCardReject || !reflect.DeepEqual(got.Options, opts) || !reflect.DeepEqual(got.AllowedResponders, []string{"kaz"}) ||
		got.SubjectID != "gsb_1" || got.SubjectDigest != "sha256:abc" ||
		got.ResolvedAt != nil || got.ResolvedBy != "" || got.ResolvedReplyMessageID != 0 || !got.CreatedAt.Equal(c1.CreatedAt) {
		t.Fatalf("card = %+v", got)
	}

	c2 := &domain.GateCard{ID: "gc_2", WorkItemID: "wi_1", InstanceID: "ins_1", StepID: "stp_gate", Channel: "review",
		QuestionMessageID: 102, QuestionSeq: 8, Options: opts[:1], CreatedAt: c1.CreatedAt.Add(time.Minute)}
	c3 := &domain.GateCard{ID: "gc_3", WorkItemID: "wi_1", InstanceID: "ins_1", StepID: "stp_other", Channel: "review",
		QuestionMessageID: 103, QuestionSeq: 9, Options: opts[:1], CreatedAt: c1.CreatedAt.Add(2 * time.Minute)}
	n, err := s.SupersedeOpenGateCards(ctx, "wi_1", "stp_gate")
	if err != nil || n != 1 {
		t.Fatalf("supersede = %d, %v", n, err)
	}
	must(t, s.CreateGateCard(ctx, c2))
	must(t, s.CreateGateCard(ctx, c3))
	must(t, s.CreateGateCard(ctx, &domain.GateCard{ID: "gc_x", WorkItemID: "wi_2", InstanceID: "ins_1", StepID: "stp_gate",
		Channel: "review", QuestionMessageID: 104, Options: opts}))

	list, err := s.ListGateCardsByWorkItem(ctx, "wi_1")
	if err != nil || len(list) != 3 || list[0].ID != "gc_3" || list[1].ID != "gc_2" || list[2].ID != "gc_1" {
		t.Fatalf("list = %v, %v", list, err)
	}
	if list[2].Status != domain.GateCardSuperseded || list[1].Status != domain.GateCardOpen || list[1].AllowedResponders != nil ||
		list[2].SubjectDigest != "sha256:abc" || list[1].SubjectID != "" || list[1].SubjectDigest != "" {
		t.Fatalf("statuses = %+v %+v", list[2], list[1])
	}
	if err := s.ResolveGateCard(ctx, "gc_1", 500, "kaz", time.Now()); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("resolve superseded: %v", err)
	}
	if err := s.ResolveGateCard(ctx, "gc_missing", 500, "kaz", time.Now()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("resolve missing: %v", err)
	}
	at := time.Date(2026, 12, 2, 3, 4, 5, 0, time.UTC)
	must(t, s.ResolveGateCard(ctx, "gc_2", 501, "kaz", at))
	if err := s.ResolveGateCard(ctx, "gc_2", 502, "other", at); !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("resolve twice: %v", err)
	}
	got, err = s.GetGateCardByMessageID(ctx, 102)
	if err != nil || got.Status != domain.GateCardResolved || got.ResolvedReplyMessageID != 501 || got.ResolvedBy != "kaz" ||
		got.ResolvedAt == nil || !got.ResolvedAt.Equal(at) {
		t.Fatalf("resolved = %+v, %v", got, err)
	}
	if n, err := s.SupersedeOpenGateCards(ctx, "wi_1", "stp_gate"); err != nil || n != 0 {
		t.Fatalf("supersede resolved = %d, %v", n, err)
	}

	for id, want := range map[string]bool{"gc_x": true, "gc_2": false, "gc_1": false, "gc_missing": false} {
		if ok, err := s.SupersedeGateCard(ctx, id); err != nil || ok != want {
			t.Fatalf("supersede %s = %t, %v, want %t", id, ok, err, want)
		}
	}
	if ok, err := s.SupersedeGateCard(ctx, "gc_x"); err != nil || ok {
		t.Fatalf("supersede twice = %t, %v", ok, err)
	}
	got, err = s.GetGateCardByMessageID(ctx, 104)
	if err != nil || got.Status != domain.GateCardSuperseded {
		t.Fatalf("superseded = %+v, %v", got, err)
	}
	got, err = s.GetGateCardByMessageID(ctx, 103)
	if err != nil || got.Status != domain.GateCardOpen {
		t.Fatalf("other card = %+v, %v", got, err)
	}
}
