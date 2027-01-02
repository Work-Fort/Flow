// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkItemMedia runs the WorkItemMediaStore contract tests.
func RunWorkItemMedia(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("attachments", func(t *testing.T) { runWorkItemAttachments(t, open(t)) })
	t.Run("comments", func(t *testing.T) { runWorkItemComments(t, open(t)) })
}

func runWorkItemAttachments(t *testing.T, s domain.Store) {
	ctx := context.Background()
	if _, err := s.GetWorkItemAttachment(ctx, "att_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing attachment: %v", err)
	}
	if err := s.DeleteWorkItemAttachment(ctx, "att_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("delete missing attachment: %v", err)
	}
	if list, err := s.ListWorkItemAttachments(ctx, "wi_1"); err != nil || len(list) != 0 {
		t.Fatalf("empty list = %v, %v", list, err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a1 := &domain.WorkItemAttachment{ID: "att_1", WorkItemID: "wi_1", Filename: "cut.mp4", ContentType: "video/mp4",
		SizeBytes: 1234, StorageKey: "wi_1/att_1", SharkfinAttachmentID: "att_sf", Source: domain.AttachmentSourceSharkfin,
		CreatedBy: "kaz", CreatedAt: t0, SHA256: strings.Repeat("a", 64)}
	must(t, s.CreateWorkItemAttachment(ctx, a1))
	if err := s.CreateWorkItemAttachment(ctx, &domain.WorkItemAttachment{ID: "att_1", WorkItemID: "wi_1", Filename: "x", StorageKey: "x"}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate attachment: %v", err)
	}
	a2 := &domain.WorkItemAttachment{ID: "att_2", WorkItemID: "wi_1", Filename: "shot.png", ContentType: "image/png",
		SizeBytes: 9, StorageKey: "wi_1/att_2", Source: domain.AttachmentSourceUpload, CreatedAt: t0.Add(time.Minute)}
	must(t, s.CreateWorkItemAttachment(ctx, a2))
	must(t, s.CreateWorkItemAttachment(ctx, &domain.WorkItemAttachment{ID: "att_3", WorkItemID: "wi_2", Filename: "o", StorageKey: "wi_2/att_3"}))

	got, err := s.GetWorkItemAttachment(ctx, "att_1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, a1) {
		t.Fatalf("attachment = %+v, want %+v", got, a1)
	}
	list, err := s.ListWorkItemAttachments(ctx, "wi_1")
	if err != nil || len(list) != 2 || list[0].ID != "att_1" || list[1].ID != "att_2" {
		t.Fatalf("list = %v, %v", list, err)
	}
	must(t, s.DeleteWorkItemAttachment(ctx, "att_1"))
	if _, err := s.GetWorkItemAttachment(ctx, "att_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get deleted attachment: %v", err)
	}
	if list, err := s.ListWorkItemAttachments(ctx, "wi_1"); err != nil || len(list) != 1 || list[0].ID != "att_2" {
		t.Fatalf("list after delete = %v, %v", list, err)
	}
}

func runWorkItemComments(t *testing.T, s domain.Store) {
	ctx := context.Background()
	if _, err := s.GetWorkItemComment(ctx, "cmt_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing comment: %v", err)
	}
	if err := s.UpdateWorkItemComment(ctx, &domain.WorkItemComment{ID: "cmt_none"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("update missing comment: %v", err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	c1 := &domain.WorkItemComment{ID: "cmt_1", WorkItemID: "wi_1", AuthorPrincipal: "kaz", AuthorDisplayName: "Kaz",
		Body: "Looks good @flow-lead", AttachmentIDs: []string{"att_1", "att_2"}, Kind: domain.CommentKindReview, CreatedAt: t0}
	must(t, s.CreateWorkItemComment(ctx, c1))
	if err := s.CreateWorkItemComment(ctx, &domain.WorkItemComment{ID: "cmt_1", WorkItemID: "wi_1"}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate comment: %v", err)
	}
	c2 := &domain.WorkItemComment{ID: "cmt_2", WorkItemID: "wi_1", AuthorPrincipal: "bot", Body: "second", CreatedAt: t0.Add(time.Second)}
	must(t, s.CreateWorkItemComment(ctx, c2))
	must(t, s.CreateWorkItemComment(ctx, &domain.WorkItemComment{ID: "cmt_3", WorkItemID: "wi_2", Body: "other"}))

	got, err := s.GetWorkItemComment(ctx, "cmt_1")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c1) {
		t.Fatalf("comment = %+v, want %+v", got, c1)
	}
	got2, err := s.GetWorkItemComment(ctx, "cmt_2")
	if err != nil || got2.Kind != domain.CommentKindComment || got2.AttachmentIDs != nil || got2.EditedAt != nil || got2.DeletedAt != nil {
		t.Fatalf("defaults = %+v, %v", got2, err)
	}

	// The link to the notice stays as it is when the comment is edited.
	if err := s.SetWorkItemCommentNotice(ctx, "cmt_none", "show", 1); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("notice of a missing comment: %v", err)
	}
	const messageID = int64(1) << 40
	must(t, s.SetWorkItemCommentNotice(ctx, "cmt_1", "show", messageID))

	edited := t0.Add(time.Hour)
	got.Body, got.AttachmentIDs, got.EditedAt = "edited", nil, &edited
	must(t, s.UpdateWorkItemComment(ctx, got))
	deleted := t0.Add(2 * time.Hour)
	got2.DeletedAt = &deleted
	must(t, s.UpdateWorkItemComment(ctx, got2))

	list, err := s.ListWorkItemComments(ctx, "wi_1")
	if err != nil || len(list) != 2 || list[0].ID != "cmt_1" || list[1].ID != "cmt_2" {
		t.Fatalf("list = %v, %v", list, err)
	}
	if list[0].Body != "edited" || list[0].AttachmentIDs != nil || list[0].EditedAt == nil || !list[0].EditedAt.Equal(edited) ||
		list[0].CreatedAt != t0 || list[0].AuthorDisplayName != "Kaz" ||
		list[0].SharkfinChannel != "show" || list[0].SharkfinMessageID != messageID {
		t.Fatalf("edited comment = %+v", list[0])
	}
	if list[1].DeletedAt == nil || !list[1].DeletedAt.Equal(deleted) || list[1].SharkfinChannel != "" || list[1].SharkfinMessageID != 0 {
		t.Fatalf("deleted comment = %+v", list[1])
	}
}
