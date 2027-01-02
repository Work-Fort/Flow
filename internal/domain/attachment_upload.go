// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"time"
)

var (
	// ErrUploadSettled means an upload can't be committed any more: it was
	// committed already, or expired.
	ErrUploadSettled = errors.New("upload is already committed or expired")
	// ErrObjectLost means the cleanup took a stored object before the attachment
	// that it is for was recorded. The caller stores it again.
	ErrObjectLost = errors.New("the stored file was cleaned up before it was recorded")
	// ErrMediaQuotaExceeded means the storage quota has no room for a file.
	ErrMediaQuotaExceeded = errors.New("storage quota exceeded")
)

// AttachmentUpload is a file that a client sends straight to the object storage.
// It becomes an attachment when it is committed.
type AttachmentUpload struct {
	ID         string
	WorkItemID string
	Filename   string
	// ContentType is what the caller declared, or what the file name suggests.
	ContentType string
	SizeBytes   int64
	// StagingKey is where the client puts the bytes. It is never the key of an
	// attachment.
	StagingKey string
	// DeclaredSHA256 is the caller's claim, never proof of what is stored.
	DeclaredSHA256 string
	// QuotaID names the reservation of SizeBytes, or is empty.
	QuotaID   string
	CreatedBy string
	CreatedAt time.Time
	// CommitBy is when an upload that wasn't committed is given up. It is later
	// than the end of the presigned URL, as a PUT may take long.
	CommitBy time.Time
	// AttachmentID is set once the upload is committed.
	AttachmentID string
}

// Committed reports whether the upload became an attachment.
func (u *AttachmentUpload) Committed() bool { return u.AttachmentID != "" }

// ObjectDeletion is a stored object that nothing refers to, or soon won't.
type ObjectDeletion struct {
	StorageKey string
	// QuotaID is the reservation to give back once the object is gone, or empty.
	QuotaID string
	// NotBefore is when the object may be deleted.
	NotBefore time.Time
	// AgainAt, if not zero, is when it is deleted once more, for a PUT that
	// arrives after the first time.
	AgainAt time.Time
	// Attempts counts the failed ones.
	Attempts int
}

// QuotaReservation is the storage quota reservation of an attachment.
type QuotaReservation struct{ AttachmentID, QuotaID string }

// AttachmentUploadStore persists direct uploads, and the objects to delete.
type AttachmentUploadStore interface {
	// CreateAttachmentUpload stores u.
	CreateAttachmentUpload(ctx context.Context, u *AttachmentUpload) error
	// GetAttachmentUpload returns ErrNotFound when there is none.
	GetAttachmentUpload(ctx context.Context, id string) (*AttachmentUpload, error)
	// DeleteAttachmentUpload forgets an upload that isn't committed.
	DeleteAttachmentUpload(ctx context.Context, id string) error
	// CountPendingUploads counts the uncommitted uploads of a work item.
	CountPendingUploads(ctx context.Context, workItemID string) (int, error)
	// CountUploadsSince counts the uploads that createdBy started since then.
	CountUploadsSince(ctx context.Context, createdBy string, since time.Time) (int, error)
	// CommitAttachmentUpload turns an upload into a, as RecordAttachment does, and
	// queues its staging object for deletion, now and again at stagingAgain. It
	// returns ErrUploadSettled when the upload isn't pending at now.
	CommitAttachmentUpload(ctx context.Context, uploadID string, a *WorkItemAttachment, now, stagingAgain time.Time) error
	// ExpireAttachmentUploads forgets the uncommitted uploads whose CommitBy has
	// passed and queues their staging objects for deletion, now and again at
	// stagingAgain. It also forgets uploads committed before committedBefore.
	ExpireAttachmentUploads(ctx context.Context, now, stagingAgain, committedBefore time.Time) (expired int, err error)
	// ExpireAttachmentUpload makes ExpireAttachmentUploads take a pending upload
	// the next time.
	ExpireAttachmentUpload(ctx context.Context, id string) error

	// RecordAttachment stores a, whose object is queued for deletion, and takes it
	// out of the queue, in one transaction. It returns ErrObjectLost when the
	// object isn't in the queue any more or is being deleted, and ErrNotFound when
	// the work item is gone.
	RecordAttachment(ctx context.Context, a *WorkItemAttachment) error
	// ListReservedAttachments returns the quota reservations of attachments that
	// aren't known to be committed.
	ListReservedAttachments(ctx context.Context, limit int) ([]QuotaReservation, error)
	// SetAttachmentQuotaCommitted records that it is.
	SetAttachmentQuotaCommitted(ctx context.Context, id string) error

	// QueueObjectDeletion adds d, or replaces what is queued for its key. The
	// database itself queues the objects of deleted attachments, also of those that
	// go with their work item.
	QueueObjectDeletion(ctx context.Context, d ObjectDeletion) error
	// ClaimObjectDeletions returns what is due at now. Nobody else gets it until
	// lease has passed. key, if not empty, is the only one to claim.
	ClaimObjectDeletions(ctx context.Context, key string, now time.Time, lease time.Duration, limit int) ([]ObjectDeletion, error)
	// FinishObjectDeletion records that the object of a claimed deletion is gone: it
	// forgets d, or keeps it, without its QuotaID, until AgainAt.
	FinishObjectDeletion(ctx context.Context, d ObjectDeletion, now time.Time) error
	// RetryObjectDeletion puts a claimed deletion back until notBefore.
	RetryObjectDeletion(ctx context.Context, key string, notBefore time.Time) error
}

// MediaObjectStore keeps the bytes of attachments in Flow's database, in parts of
// MediaPartSize, of which only the last may be shorter.
type MediaObjectStore interface {
	// BeginMediaObject starts an object, replacing what is there.
	BeginMediaObject(ctx context.Context, key string) error
	// AppendMediaPart stores part seq, counted from 0.
	AppendMediaPart(ctx context.Context, key string, seq int64, data []byte) error
	// FinishMediaObject makes the object readable.
	FinishMediaObject(ctx context.Context, key string, size int64) error
	// MediaObjectSize returns ErrNotFound when there is no finished object.
	MediaObjectSize(ctx context.Context, key string) (int64, error)
	// ReadMediaPart returns ErrNotFound when there is no such part.
	ReadMediaPart(ctx context.Context, key string, seq int64) ([]byte, error)
	// DeleteMediaObject removes the object; a missing one is no error.
	DeleteMediaObject(ctx context.Context, key string) error
}

// MediaPartSize is the size of the parts of a MediaObjectStore.
const MediaPartSize = 1 << 20
