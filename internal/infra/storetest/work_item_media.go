// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunWorkItemMedia runs the WorkItemMediaStore, AttachmentUploadStore and
// MediaObjectStore contract tests.
func RunWorkItemMedia(t *testing.T, open func(t *testing.T) domain.Store) {
	t.Run("attachments", func(t *testing.T) { runWorkItemAttachments(t, open(t)) })
	t.Run("comments", func(t *testing.T) { runWorkItemComments(t, open(t)) })
	t.Run("object deletion claims", func(t *testing.T) { runObjectDeletionClaims(t, open(t)) })
	t.Run("objects", func(t *testing.T) { runMediaObjects(t, open(t)) })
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

// RunAttachmentUploads covers direct uploads and the queue of objects to delete. db is
// the database of s: Flow never deletes work items itself.
func RunAttachmentUploads(t *testing.T, db *sql.DB, s domain.Store) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	later := func(d time.Duration) time.Time { return t0.Add(d) }
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_up", Name: "up", Version: 1,
		Steps: []domain.Step{{ID: "stp_up", TemplateID: "tpl_up", Key: "a", Name: "A", Type: domain.StepTypeTask}}}))
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_up", TemplateID: "tpl_up", TemplateVersion: 1, TeamID: "t", Name: "up"}))
	for _, id := range []string{"wi_up", "wi_gone"} {
		must(t, s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins_up", Title: id, CurrentStepID: "stp_up", Priority: domain.PriorityNormal}))
	}
	upload := func(id, item string) *domain.AttachmentUpload {
		u := &domain.AttachmentUpload{ID: id, WorkItemID: item, Filename: id + ".png", ContentType: "image/png", SizeBytes: 5 << 30,
			StagingKey: "pending/" + id, DeclaredSHA256: "ab", QuotaID: "q_" + id, CreatedBy: "kaz", CreatedAt: t0, CommitBy: later(time.Hour)}
		must(t, s.CreateAttachmentUpload(ctx, u))
		return u
	}
	attachment := func(id, item, quota string) *domain.WorkItemAttachment {
		return &domain.WorkItemAttachment{ID: id, WorkItemID: item, Filename: "f", ContentType: "image/png", SizeBytes: 1, StorageKey: "blobs/" + id,
			Source: domain.AttachmentSourceUpload, CreatedAt: t0, InlineSafe: true, QuotaID: quota}
	}
	// due claims everything that is due and returns it by key.
	due := func(at time.Time) map[string]domain.ObjectDeletion {
		t.Helper()
		list, err := s.ClaimObjectDeletions(ctx, "", at, time.Minute, 100)
		must(t, err)
		out := map[string]domain.ObjectDeletion{}
		for _, d := range list {
			out[d.StorageKey] = d
		}
		return out
	}

	u := upload("upl_1", "wi_up")
	if got, err := s.GetAttachmentUpload(ctx, u.ID); err != nil || !reflect.DeepEqual(got, u) {
		t.Fatalf("upload = %+v, %v, want %+v", got, err, u)
	}
	if err := s.CreateAttachmentUpload(ctx, u); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Errorf("duplicate upload: %v", err)
	}
	if _, err := s.GetAttachmentUpload(ctx, "upl_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing upload: %v", err)
	}
	upload("upl_late", "wi_up")
	upload("upl_gone", "wi_gone")
	upload("upl_refused", "wi_up")
	if n, err := s.CountPendingUploads(ctx, "wi_up"); err != nil || n != 3 {
		t.Errorf("pending = %d, %v", n, err)
	}
	if n, err := s.CountUploadsSince(ctx, "kaz", t0.Add(-time.Second)); err != nil || n != 4 {
		t.Errorf("recent = %d, %v", n, err)
	}
	if n, err := s.CountUploadsSince(ctx, "kaz", t0); err != nil || n != 0 {
		t.Errorf("recent, later = %d, %v", n, err)
	}
	must(t, s.DeleteAttachmentUpload(ctx, "upl_refused"))

	// An attachment is only recorded while its object is queued and nobody deletes it.
	a := attachment("att_up", "wi_up", u.QuotaID)
	commit := func(a *domain.WorkItemAttachment, at time.Time) error {
		return s.CommitAttachmentUpload(ctx, u.ID, a, at, later(2*time.Hour))
	}
	if err := commit(a, t0); !errors.Is(err, domain.ErrObjectLost) {
		t.Errorf("commit without a queued object: %v", err)
	}
	intent := domain.ObjectDeletion{StorageKey: a.StorageKey, NotBefore: later(10 * time.Minute)}
	must(t, s.QueueObjectDeletion(ctx, intent))
	if got := due(later(9 * time.Minute)); len(got) != 0 {
		t.Errorf("due too early: %v", got)
	}
	if got := due(later(10 * time.Minute)); len(got) != 1 {
		t.Errorf("due = %v", got)
	}
	if err := commit(a, t0); !errors.Is(err, domain.ErrObjectLost) {
		t.Errorf("commit of an object that is being deleted: %v", err)
	}
	must(t, s.RetryObjectDeletion(ctx, a.StorageKey, later(time.Hour)))
	if err := commit(a, t0); !errors.Is(err, domain.ErrObjectLost) {
		t.Errorf("commit of an object that may be deleted: %v", err)
	}
	if got, err := s.GetAttachmentUpload(ctx, u.ID); err != nil || got.Committed() {
		t.Errorf("after failed commits: %+v, %v", got, err)
	}
	must(t, s.FinishObjectDeletion(ctx, intent, later(time.Hour)))
	must(t, s.QueueObjectDeletion(ctx, intent))
	if err := commit(a, later(time.Hour)); !errors.Is(err, domain.ErrUploadSettled) {
		t.Errorf("commit of an expired upload: %v", err)
	}
	must(t, commit(a, t0))
	if got, err := s.GetWorkItemAttachment(ctx, a.ID); err != nil || !reflect.DeepEqual(got, a) {
		t.Errorf("attachment = %+v, %v, want %+v", got, err, a)
	}
	if got, err := s.GetAttachmentUpload(ctx, u.ID); err != nil || got.AttachmentID != a.ID {
		t.Errorf("committed = %+v, %v", got, err)
	}
	second := attachment("att_second", "wi_up", u.QuotaID)
	must(t, s.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: second.StorageKey, NotBefore: later(10 * time.Minute)}))
	if err := commit(second, t0); !errors.Is(err, domain.ErrUploadSettled) {
		t.Errorf("second commit: %v", err)
	}
	if _, err := s.GetWorkItemAttachment(ctx, second.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("second attachment: %v", err)
	}

	// The staging object goes now, and again later.
	got := due(t0)
	d, ok := got[u.StagingKey]
	if !ok || len(got) != 1 || d.QuotaID != "" || !d.AgainAt.Equal(later(2*time.Hour)) {
		t.Fatalf("after the commit = %+v", got)
	}
	must(t, s.FinishObjectDeletion(ctx, d, t0))
	if got := due(later(9 * time.Minute)); len(got) != 0 {
		t.Errorf("staging object is due too early: %+v", got)
	}
	// A claim ends when its lease does.
	if got := due(later(2 * time.Hour)); len(got) != 2 || got[u.StagingKey].QuotaID != "" {
		t.Errorf("second time = %+v", got)
	}
	if got := due(later(2 * time.Hour)); len(got) != 0 {
		t.Errorf("claimed twice: %+v", got)
	}
	got = due(later(2*time.Hour + time.Minute))
	if len(got) != 2 {
		t.Errorf("after the lease = %+v", got)
	}
	for _, d := range got {
		must(t, s.FinishObjectDeletion(ctx, d, later(3*time.Hour)))
	}
	if got := due(later(100 * time.Hour)); len(got) != 0 {
		t.Errorf("still queued: %+v", got)
	}

	// Quota reservations of attachments.
	if list, err := s.ListReservedAttachments(ctx, 10); err != nil || len(list) != 1 || list[0] != (domain.QuotaReservation{AttachmentID: a.ID, QuotaID: u.QuotaID}) {
		t.Errorf("reserved = %v, %v", list, err)
	}
	must(t, s.SetAttachmentQuotaCommitted(ctx, a.ID))
	if list, err := s.ListReservedAttachments(ctx, 10); err != nil || len(list) != 0 {
		t.Errorf("reserved after the commit = %v, %v", list, err)
	}

	// Deleting an attachment, or its work item, queues the objects.
	must(t, s.DeleteWorkItemAttachment(ctx, a.ID))
	if got := due(t0); len(got) != 1 || got[a.StorageKey].QuotaID != u.QuotaID {
		t.Errorf("after the deletion = %+v", got)
	}
	must(t, s.FinishObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: a.StorageKey}, t0))
	for _, id := range []string{"att_g1", "att_g2"} {
		must(t, s.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: "blobs/" + id, NotBefore: later(time.Hour)}))
		must(t, s.RecordAttachment(ctx, attachment(id, "wi_gone", "q_"+id)))
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM work_items WHERE id = 'wi_gone'`); err != nil {
		t.Fatal(err)
	}
	if got := due(t0); len(got) != 2 || got["blobs/att_g1"].QuotaID != "q_att_g1" || got["blobs/att_g2"].QuotaID != "q_att_g2" {
		t.Errorf("after the item's deletion = %+v", got)
	}
	must(t, s.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: "blobs/att_x", NotBefore: later(1000 * time.Hour)}))
	if err := s.RecordAttachment(ctx, attachment("att_x", "wi_gone", "")); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("attachment of a deleted item: %v", err)
	}

	// Its pending upload is given up at once, the other one when it expires.
	n, err := s.ExpireAttachmentUploads(ctx, t0, later(24*time.Hour), t0)
	if got := due(t0); err != nil || n != 1 || len(got) != 1 || got["pending/upl_gone"].QuotaID != "q_upl_gone" || !got["pending/upl_gone"].AgainAt.Equal(later(24*time.Hour)) {
		t.Errorf("expired = %d, %v, %+v", n, err, got)
	}
	must(t, s.ExpireAttachmentUpload(ctx, "upl_late"))
	must(t, s.ExpireAttachmentUpload(ctx, u.ID)) // is committed: stays
	if n, err := s.ExpireAttachmentUploads(ctx, t0, later(24*time.Hour), t0); err != nil || n != 1 {
		t.Errorf("expired = %d, %v", n, err)
	}
	if _, err := s.GetAttachmentUpload(ctx, "upl_late"); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("expired upload: %v", err)
	}
	if _, err := s.GetAttachmentUpload(ctx, u.ID); err != nil {
		t.Errorf("committed upload: %v", err)
	}
	if _, err := s.ExpireAttachmentUploads(ctx, later(time.Hour), later(24*time.Hour), later(time.Hour)); err != nil {
		t.Error(err)
	}
	if _, err := s.GetAttachmentUpload(ctx, u.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("old committed upload: %v", err)
	}
}

// runObjectDeletionClaims checks that sweepers never get the same object.
func runObjectDeletionClaims(t *testing.T, s domain.Store) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const objects, sweepers = 30, 4
	for i := range objects {
		must(t, s.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: fmt.Sprintf("blobs/%02d", i), NotBefore: t0}))
	}
	claimed := make([][]domain.ObjectDeletion, sweepers)
	errs := make([]error, sweepers)
	var wg sync.WaitGroup
	for i := range sweepers {
		wg.Go(func() {
			for range objects {
				list, err := s.ClaimObjectDeletions(ctx, "", t0, time.Hour, 2)
				if err != nil {
					errs[i] = err
					return
				}
				claimed[i] = append(claimed[i], list...)
			}
		})
	}
	wg.Wait()
	must(t, errors.Join(errs...))
	seen := map[string]int{}
	for _, d := range slices.Concat(claimed...) {
		seen[d.StorageKey]++
	}
	if len(seen) != objects || len(slices.Concat(claimed...)) != objects {
		t.Errorf("claimed = %v", seen)
	}
}

func runMediaObjects(t *testing.T, s domain.Store) {
	ctx := context.Background()
	const key = "flow/blobs/att_1"
	must(t, s.BeginMediaObject(ctx, key))
	for i := range int64(40) { // more than one batch of a deletion
		must(t, s.AppendMediaPart(ctx, key, i, []byte{byte(i), 0, 0xff}))
	}
	if _, err := s.MediaObjectSize(ctx, key); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("size of an unfinished object: %v", err)
	}
	must(t, s.FinishMediaObject(ctx, key, 1<<40))
	if n, err := s.MediaObjectSize(ctx, key); err != nil || n != 1<<40 {
		t.Errorf("size = %d, %v", n, err)
	}
	if b, err := s.ReadMediaPart(ctx, key, 39); err != nil || !reflect.DeepEqual(b, []byte{39, 0, 0xff}) {
		t.Errorf("part = %v, %v", b, err)
	}
	if _, err := s.ReadMediaPart(ctx, key, 40); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("missing part: %v", err)
	}
	// Starting again leaves nothing of the old object.
	must(t, s.BeginMediaObject(ctx, key))
	if _, err := s.ReadMediaPart(ctx, key, 0); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("part of the old object: %v", err)
	}
	for range 2 {
		must(t, s.DeleteMediaObject(ctx, key))
	}
	if err := s.FinishMediaObject(ctx, key, 1); !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("finish a deleted object: %v", err)
	}
}
