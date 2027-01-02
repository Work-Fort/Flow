// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/media"
)

const (
	// pendingPrefix and blobPrefix keep the keys of uploads and of attachments apart.
	// A presigned URL is only ever for a key below the first.
	pendingPrefix = "flow/pending/"
	blobPrefix    = "flow/blobs/"
	// transitPrefix is for files that only pass through the storage.
	transitPrefix = "flow/transit/"

	// uploadURLTTL is how long a presigned PUT can be started.
	uploadURLTTL = 15 * time.Minute
	// slowestUpload, in bytes a second, and commitSlack say how much longer the
	// commit of an upload is waited for.
	slowestUpload = 256 << 10
	commitSlack   = 5 * time.Minute
	// lateUploadGrace is when the staging key of an upload that was given up is
	// deleted once more, for a PUT that was even slower.
	lateUploadGrace = 24 * time.Hour
	// keepCommitted is how long a commit can be repeated.
	keepCommitted = 7 * 24 * time.Hour

	// DefaultUploadsPerMinute is how many direct uploads one caller may start.
	DefaultUploadsPerMinute = 120

	storageCheckTimeout = 30 * time.Second
	storageCopyTimeout  = 5 * time.Minute
	// CommitUploadTimeout bounds CommitUpload.
	CommitUploadTimeout = 2*storageCheckTimeout + storageCopyTimeout + 30*time.Second
	// copyIntent is when the copy of a commit that came to nothing is deleted. It is
	// longer than a commit can take.
	copyIntent = 15 * time.Minute
	// storeIntent is the same for a file that Flow stores itself.
	storeIntent = 2 * time.Hour

	// DefaultMediaSweepInterval is how often stored files that nothing refers to are
	// deleted.
	DefaultMediaSweepInterval = time.Minute
	sweepBatch                = 50
	sweepBatches              = 20
	// sweepLease is how long a sweeper has for a batch.
	sweepLease       = 10 * time.Minute
	maxDeletionRetry = time.Hour
)

var (
	// ErrDirectUploadsOff means that files go through Flow.
	ErrDirectUploadsOff = errors.New("this Flow has no object storage that takes files directly")
	// ErrUploadRateLimited means a caller starts too many uploads.
	ErrUploadRateLimited = errors.New("too many uploads were started in the last minute")
	// ErrUploadIncomplete means the storage doesn't have the file as it was announced.
	ErrUploadIncomplete = errors.New("the file is not uploaded")
	// ErrStorageUnavailable means the storage gave no answer. Nothing is lost: the
	// same call can be made again.
	ErrStorageUnavailable = errors.New("the object storage did not answer")
)

// MediaQuota accounts for the bytes of attachments, in whatever a Fort shares a
// quota with. Each reservation has an ID. All methods are idempotent per ID: Flow
// calls them again after an error or a crash.
type MediaQuota interface {
	// Reserve sets bytes aside for id, atomically with all other reservations. It
	// returns an error that is domain.ErrMediaQuotaExceeded when they don't fit.
	Reserve(ctx context.Context, id string, bytes int64) error
	// Commit turns the reservation into stored bytes. It does nothing for an ID that
	// was released.
	Commit(ctx context.Context, id string) error
	// Release gives the bytes of id back, reserved or committed. It does nothing for
	// an unknown ID.
	Release(ctx context.Context, id string) error
}

// unlimitedQuota is the quota of a Flow without one.
type unlimitedQuota struct{}

func (unlimitedQuota) Reserve(context.Context, string, int64) error { return nil }
func (unlimitedQuota) Commit(context.Context, string) error         { return nil }
func (unlimitedQuota) Release(context.Context, string) error        { return nil }

// longID is an ID that is never given twice, as the storage keys are made of them.
func longID(prefix string) string {
	return prefix + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")
}

// directStore is the storage that clients reach themselves, or nil.
func (s *Service) directStore() media.DirectStore {
	if s.media == nil {
		return nil
	}
	if d, ok := s.media.Store.(media.DirectStore); ok && d.Direct() {
		return d
	}
	return nil
}

// DirectUploads reports whether clients send files straight to the object storage.
func (s *Service) DirectUploads() bool { return s.directStore() != nil }

// InitUploadRequest announces a file.
type InitUploadRequest struct {
	WorkItemID, Filename, ContentType string
	SizeBytes                         int64
	// SHA256 is optional: lowercase hex.
	SHA256    string
	CreatedBy string
}

// InitUpload starts a direct upload. The caller checks that CreatedBy may write to
// the item. Errors:
//   - ErrDirectUploadsOff when files go through Flow
//   - domain.ErrNotFound if the item does not exist
//   - ErrAttachmentTooLarge, ErrUploadRateLimited and domain.ErrMediaQuotaExceeded
//     for the limits
func (s *Service) InitUpload(ctx context.Context, req InitUploadRequest) (*domain.AttachmentUpload, media.PresignedPut, error) {
	var none media.PresignedPut
	store := s.directStore()
	if store == nil {
		return nil, none, ErrDirectUploadsOff
	}
	if req.SizeBytes < 0 {
		return nil, none, fmt.Errorf("%w: size_bytes is negative", domain.ErrValidation)
	}
	if sum, err := hex.DecodeString(req.SHA256); req.SHA256 != "" && (err != nil || len(sum) != 32 || req.SHA256 != strings.ToLower(req.SHA256)) {
		return nil, none, fmt.Errorf("%w: sha256 is not 64 lowercase hex characters", domain.ErrValidation)
	}
	if limit := min(s.media.MaxUploadBytes, media.MaxDirectBytes); req.SizeBytes > limit {
		return nil, none, fmt.Errorf("%w: %d bytes, the limit is %d", ErrAttachmentTooLarge, req.SizeBytes, limit)
	}
	if err := s.roomForAttachment(ctx, req.WorkItemID); err != nil {
		return nil, none, err
	}
	now := s.media.Signer.Now().UTC()
	if limit := s.media.UploadsPerMinute; limit > 0 {
		n, err := s.store.CountUploadsSince(ctx, req.CreatedBy, now.Add(-time.Minute))
		if err != nil {
			return nil, none, err
		}
		if n >= limit {
			return nil, none, fmt.Errorf("%w: the limit is %d", ErrUploadRateLimited, limit)
		}
	}
	name := cleanFilename(req.Filename)
	u := &domain.AttachmentUpload{
		ID: longID("upl"), WorkItemID: req.WorkItemID, Filename: name, ContentType: declaredContentType(req.ContentType, name, nil),
		SizeBytes: req.SizeBytes, DeclaredSHA256: req.SHA256, CreatedBy: req.CreatedBy, CreatedAt: now,
		CommitBy: now.Add(uploadURLTTL + time.Duration(req.SizeBytes/slowestUpload)*time.Second + commitSlack),
	}
	u.StagingKey = pendingPrefix + u.ID
	if s.media.Quota != nil {
		u.QuotaID = u.ID
	}
	put, err := store.PresignPut(u.StagingKey, u.SizeBytes, u.DeclaredSHA256, uploadURLTTL)
	if err != nil {
		return nil, none, err
	}
	// The row first: whatever happens to the reservation, the row expires and gives
	// it back.
	if err := s.store.CreateAttachmentUpload(ctx, u); err != nil {
		return nil, none, err
	}
	if err := s.quota().Reserve(ctx, u.ID, u.SizeBytes); err != nil {
		clean := context.WithoutCancel(ctx)
		if errors.Is(err, domain.ErrMediaQuotaExceeded) {
			err = errors.Join(err, s.store.DeleteAttachmentUpload(clean, u.ID))
		} else {
			err = errors.Join(fmt.Errorf("%w: reserve storage quota: %w", ErrStorageUnavailable, err), s.store.ExpireAttachmentUpload(clean, u.ID))
		}
		return nil, none, err
	}
	return u, put, nil
}

func (s *Service) quota() MediaQuota {
	if s.media == nil || s.media.Quota == nil {
		return unlimitedQuota{}
	}
	return s.media.Quota
}

// roomForAttachment checks that the item exists and can have one more file.
func (s *Service) roomForAttachment(ctx context.Context, workItemID string) error {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return err
	}
	existing, err := s.store.ListWorkItemAttachments(ctx, workItemID)
	if err != nil {
		return err
	}
	pending := 0
	if s.DirectUploads() {
		if pending, err = s.store.CountPendingUploads(ctx, workItemID); err != nil {
			return err
		}
	}
	if len(existing)+pending >= maxAttachmentsPerItem {
		return fmt.Errorf("%w: a work item has at most %d attachments", domain.ErrValidation, maxAttachmentsPerItem)
	}
	return nil
}

// declaredContentType is the type a caller declares for a file, or the one that its
// name or content suggests.
func declaredContentType(declared, name string, head []byte) string {
	declared = strings.TrimSpace(declared)
	if mt, _, err := mime.ParseMediaType(declared); err != nil || mt == "application/octet-stream" || mt == "" {
		return uploadContentType(name, head)
	}
	return declared
}

// CommitUpload makes the attachment of an upload whose bytes are stored. Called
// again, it returns the same one. The caller checks that caller may write to the
// item. Errors:
//   - domain.ErrNotFound if caller has no such upload, it expired, or its attachment
//     was deleted
//   - ErrUploadIncomplete if the storage has no such file
//   - ErrStorageUnavailable if the storage doesn't answer: nothing changed
func (s *Service) CommitUpload(ctx context.Context, workItemID, uploadID, caller string) (*domain.WorkItemAttachment, error) {
	store := s.directStore()
	if store == nil {
		return nil, ErrDirectUploadsOff
	}
	u, err := s.store.GetAttachmentUpload(ctx, uploadID)
	if err != nil {
		return nil, err
	}
	if u.WorkItemID != workItemID || u.CreatedBy != caller {
		return nil, fmt.Errorf("%w: upload %s", domain.ErrNotFound, uploadID)
	}
	// From here on a caller who is gone doesn't matter: they ask again.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), CommitUploadTimeout)
	defer cancel()
	if !u.Committed() {
		a, err := s.promote(ctx, store, u)
		if err == nil {
			s.hintItem(ctx, a.WorkItemID, HintAttachmentCreated)
			s.commitQuota(ctx, domain.QuotaReservation{AttachmentID: a.ID, QuotaID: a.QuotaID})
			s.sweepObject(ctx, u.StagingKey)
			s.contentEdited(ctx, nil, a.WorkItemID, a.CreatedBy)
			return a, nil
		}
		// The same commit may have been made meanwhile, and taken the staging object.
		again, gerr := s.store.GetAttachmentUpload(ctx, uploadID)
		if gerr != nil || !again.Committed() {
			return nil, err
		}
		u = again
	}
	a, err := s.GetAttachment(ctx, u.WorkItemID, u.AttachmentID)
	if err != nil {
		return nil, err
	}
	// The first commit may have ended right after it was stored, so its hint is given
	// again: one too many only makes readers look once more.
	s.hintItem(ctx, a.WorkItemID, HintAttachmentCreated)
	// Flow may have stopped right after the first commit. This does nothing for an
	// approval of the item as it is now.
	s.contentEdited(ctx, nil, a.WorkItemID, a.CreatedBy)
	return a, nil
}

// promote checks the staging object of u and copies it, inside the storage, to a key
// that no presigned URL was ever made for.
func (s *Service) promote(ctx context.Context, store media.DirectStore, u *domain.AttachmentUpload) (*domain.WorkItemAttachment, error) {
	now := s.media.Signer.Now().UTC()
	if !now.Before(u.CommitBy) {
		return nil, fmt.Errorf("%w: upload %s expired", domain.ErrNotFound, u.ID)
	}
	check, cancel := context.WithTimeout(ctx, storageCheckTimeout)
	defer cancel()
	info, err := store.Head(check, u.StagingKey)
	if errors.Is(err, media.ErrNotFound) {
		return nil, fmt.Errorf("%w: send it to upload_url first", ErrUploadIncomplete)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
	}
	if info.Size != u.SizeBytes {
		// The object can't be replaced, so this upload is over.
		if err := s.store.ExpireAttachmentUpload(ctx, u.ID); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: it has %d bytes instead of %d; start again", ErrUploadIncomplete, info.Size, u.SizeBytes)
	}
	a := &domain.WorkItemAttachment{
		// A new ID for each try, so that no copy ever lands on a key in use.
		ID: longID("att"), WorkItemID: u.WorkItemID, Filename: u.Filename, ContentType: u.ContentType, SizeBytes: info.Size,
		Source: domain.AttachmentSourceUpload, CreatedBy: u.CreatedBy, QuotaID: u.QuotaID, CreatedAt: now,
	}
	a.StorageKey = blobPrefix + a.ID
	if info.Size == 0 {
		a.SHA256 = emptySHA256
	}
	if media.IsRaster(u.ContentType) {
		a.ContentType = "application/octet-stream"
		if info.Size > 0 {
			sniff, cancel := context.WithTimeout(ctx, storageCheckTimeout)
			defer cancel()
			head, err := store.ReadStart(sniff, u.StagingKey, info.ETag)
			if errors.Is(err, media.ErrChanged) {
				return nil, fmt.Errorf("%w: it changed while it was checked", ErrUploadIncomplete)
			}
			if err != nil {
				return nil, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
			}
			if raster := media.SniffRaster(head); raster != "" {
				a.ContentType, a.InlineSafe = raster, true
			}
		}
	}
	// Queued first: a copy that nobody records is deleted, also after a crash. The
	// reservation stays with the upload.
	if err := s.store.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: a.StorageKey, NotBefore: now.Add(copyIntent)}); err != nil {
		return nil, err
	}
	cp, cancel := context.WithTimeout(ctx, storageCopyTimeout)
	defer cancel()
	if err := store.Copy(cp, u.StagingKey, info.ETag, a.StorageKey); errors.Is(err, media.ErrChanged) {
		return nil, fmt.Errorf("%w: it changed while it was checked", ErrUploadIncomplete)
	} else if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
	}
	err = s.store.CommitAttachmentUpload(ctx, u.ID, a, s.media.Signer.Now(), u.CommitBy.Add(time.Hour))
	switch {
	case errors.Is(err, domain.ErrUploadSettled):
		s.dropObject(ctx, a.StorageKey, "")
		return nil, fmt.Errorf("%w: upload %s expired", domain.ErrNotFound, u.ID)
	case errors.Is(err, domain.ErrObjectLost):
		return nil, fmt.Errorf("%w: %w", ErrStorageUnavailable, err)
	case err != nil:
		return nil, err
	}
	return a, nil
}

// emptySHA256 is the digest of no bytes.
const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// commitQuota commits a reservation. The sweeper tries again what fails.
func (s *Service) commitQuota(ctx context.Context, r domain.QuotaReservation) {
	if r.QuotaID == "" {
		return
	}
	err := s.quota().Commit(ctx, r.QuotaID)
	if err == nil {
		err = s.store.SetAttachmentQuotaCommitted(ctx, r.AttachmentID)
	}
	if err != nil {
		log.Warn("storage quota reservation not committed yet", "attachment", r.AttachmentID, "err", err)
	}
}

// dropObject deletes an object that came to nothing, now or with the next sweep.
func (s *Service) dropObject(ctx context.Context, key, quotaID string) {
	ctx = context.WithoutCancel(ctx)
	if err := s.store.QueueObjectDeletion(ctx, domain.ObjectDeletion{StorageKey: key, QuotaID: quotaID}); err != nil {
		log.Warn("stored file not queued for deletion", "key", key, "err", err)
		return
	}
	s.sweepObject(ctx, key)
}

// sweepObject deletes a queued object right away, if it can.
func (s *Service) sweepObject(ctx context.Context, key string) {
	if s.media == nil {
		return
	}
	if _, err := s.sweepDeletions(context.WithoutCancel(ctx), key, 1); err != nil {
		log.Warn("stored file not deleted yet", "key", key, "err", err)
	}
}

// sweepDeletions deletes what is due, or only key, and returns how many entries of
// the queue it took.
func (s *Service) sweepDeletions(ctx context.Context, key string, limit int) (int, error) {
	now := s.media.Signer.Now()
	list, err := s.store.ClaimObjectDeletions(ctx, key, now, sweepLease, limit)
	if err != nil {
		return 0, err
	}
	deadline, cancel := context.WithTimeout(ctx, sweepLease-time.Minute)
	defer cancel()
	var errs []error
	for _, d := range list {
		err := s.media.Store.Delete(deadline, d.StorageKey)
		if err == nil && d.QuotaID != "" {
			err = s.quota().Release(deadline, d.QuotaID)
		}
		if err == nil {
			err = s.store.FinishObjectDeletion(ctx, d, now)
		} else {
			wait := min(time.Minute<<min(d.Attempts, 10), maxDeletionRetry)
			err = errors.Join(err, s.store.RetryObjectDeletion(ctx, d.StorageKey, now.Add(wait)))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("delete stored file %s: %w", d.StorageKey, err))
		}
	}
	return len(list), errors.Join(errs...)
}

// SweepMedia gives up uploads that expired, deletes the stored files that nothing
// refers to, and commits the quota reservations that are still open.
func (s *Service) SweepMedia(ctx context.Context) error {
	if s.media == nil {
		return nil
	}
	now := s.media.Signer.Now()
	_, err := s.store.ExpireAttachmentUploads(ctx, now, now.Add(lateUploadGrace), now.Add(-keepCommitted))
	errs := []error{err}
	for range sweepBatches {
		n, err := s.sweepDeletions(ctx, "", sweepBatch)
		errs = append(errs, err)
		if n < sweepBatch || ctx.Err() != nil {
			break
		}
	}
	if s.media.Quota != nil {
		open, err := s.store.ListReservedAttachments(ctx, sweepBatch*sweepBatches)
		errs = append(errs, err)
		for _, r := range open {
			s.commitQuota(ctx, r)
		}
	}
	return errors.Join(errs...)
}

// RunMediaSweep runs SweepMedia every interval until ctx ends; 0 turns it off, and
// so does a Flow without attachments.
func (s *Service) RunMediaSweep(ctx context.Context, interval time.Duration) {
	if s.media == nil {
		interval = 0
	}
	s.loops.Add(liveness.MediaSweep, interval, sweepBatches*sweepLease)
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := s.SweepMedia(ctx); err != nil && ctx.Err() == nil {
			log.Warn("stored files not all cleaned up; trying again", "err", err)
		}
		s.loops.Beat(liveness.MediaSweep)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
