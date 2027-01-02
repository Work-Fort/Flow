// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/media"
)

// DefaultMaxAttachmentBytes caps one work item attachment unless configured.
const DefaultMaxAttachmentBytes int64 = 2 << 30

// maxAttachmentsPerItem caps the attachments of one work item.
const maxAttachmentsPerItem = 500

// sharkfinCopyTimeout bounds copying one Sharkfin attachment.
const sharkfinCopyTimeout = 10 * time.Minute

// ErrAttachmentTooLarge is returned for an upload above the size limit.
var ErrAttachmentTooLarge = errors.New("attachment is too large")

// MediaConfig configures work item attachments.
type MediaConfig struct {
	// Store keeps the bytes; Signer signs their playback URLs. Both are
	// required.
	Store  media.Store
	Signer *media.Signer
	// MaxUploadBytes caps one attachment (<= 0: DefaultMaxAttachmentBytes).
	MaxUploadBytes int64
	// URLTTL is how long playback URLs stay valid (<= 0: media.DefaultURLTTL).
	URLTTL time.Duration
	// Quota, if set, accounts for the bytes of all attachments.
	Quota MediaQuota
	// UploadsPerMinute caps the direct uploads that one caller starts (0:
	// DefaultUploadsPerMinute, negative: no limit).
	UploadsPerMinute int
}

// WithMedia enables work item attachments. Returns s for chaining.
func (s *Service) WithMedia(cfg MediaConfig) *Service {
	if cfg.Store == nil || cfg.Signer == nil {
		return s
	}
	if cfg.MaxUploadBytes <= 0 {
		cfg.MaxUploadBytes = DefaultMaxAttachmentBytes
	}
	if cfg.URLTTL <= 0 {
		cfg.URLTTL = media.DefaultURLTTL
	}
	if cfg.UploadsPerMinute == 0 {
		cfg.UploadsPerMinute = DefaultUploadsPerMinute
	}
	s.media = &cfg
	return s
}

// MediaEnabled reports whether work item attachments are configured.
func (s *Service) MediaEnabled() bool { return s.media != nil }

// MediaKey derives a key for purpose from the media signing secret, or returns
// nil when attachments aren't configured.
func (s *Service) MediaKey(purpose string) []byte {
	if s.media == nil {
		return nil
	}
	return s.media.Signer.DeriveKey(purpose)
}

// MaxAttachmentBytes is the size limit of one attachment (0 when disabled).
func (s *Service) MaxAttachmentBytes() int64 {
	if s.media == nil {
		return 0
	}
	return s.media.MaxUploadBytes
}

func (s *Service) requireMedia() error {
	if s.media == nil {
		return fmt.Errorf("%w: work item attachments are not configured", domain.ErrInvalidState)
	}
	return nil
}

// AddAttachmentRequest uploads a file to a work item.
type AddAttachmentRequest struct {
	WorkItemID  string
	Filename    string
	ContentType string
	Body        io.Reader
	// Size is -1 when unknown.
	Size      int64
	CreatedBy string
	// Source defaults to domain.AttachmentSourceUpload.
	Source               string
	SharkfinAttachmentID string
}

// AddAttachment stores a file as an attachment of a work item. Errors:
//   - domain.ErrNotFound if the item does not exist
//   - ErrAttachmentTooLarge above the size limit
//   - domain.ErrMediaQuotaExceeded when the quota has no room
//   - domain.ErrInvalidState when attachments are not configured
func (s *Service) AddAttachment(ctx context.Context, req AddAttachmentRequest) (*domain.WorkItemAttachment, error) {
	if err := s.requireMedia(); err != nil {
		return nil, err
	}
	if err := s.roomForAttachment(ctx, req.WorkItemID); err != nil {
		return nil, err
	}
	if s.DirectUploads() && req.Size < 0 {
		// It would have to be kept on disk first.
		return nil, fmt.Errorf("%w: the size of the file is unknown", domain.ErrValidation)
	}
	limit := s.media.MaxUploadBytes
	if req.Size > limit {
		return nil, fmt.Errorf("%w: %d bytes, the limit is %d", ErrAttachmentTooLarge, req.Size, limit)
	}
	name := cleanFilename(req.Filename)
	br := bufio.NewReaderSize(io.LimitReader(req.Body, limit+1), 512)
	head, _ := br.Peek(512)
	ct := declaredContentType(req.ContentType, name, head)
	a := &domain.WorkItemAttachment{
		ID: longID("att"), WorkItemID: req.WorkItemID, Filename: name, ContentType: ct,
		SharkfinAttachmentID: req.SharkfinAttachmentID, Source: cmpOr(req.Source, domain.AttachmentSourceUpload),
		CreatedBy: req.CreatedBy,
	}
	a.InlineSafe = media.IsRaster(ct) && media.SniffRaster(head) == strings.ToLower(ct)
	a.StorageKey = a.WorkItemID + "/" + a.ID
	if s.DirectUploads() {
		a.StorageKey = blobPrefix + a.ID
	}
	if s.media.Quota != nil {
		a.QuotaID = a.ID
	}
	// Queued first: a file that nobody records is deleted, also after a crash.
	if err := s.store.QueueObjectDeletion(ctx, domain.ObjectDeletion{
		StorageKey: a.StorageKey, QuotaID: a.QuotaID, NotBefore: s.media.Signer.Now().Add(storeIntent),
	}); err != nil {
		return nil, err
	}
	if err := s.storeAttachment(ctx, a, br, req.Size, limit); err != nil {
		if !errors.Is(err, errRecordUnknown) {
			s.dropObject(ctx, a.StorageKey, a.QuotaID)
		}
		return nil, err
	}
	s.hintItem(ctx, a.WorkItemID, HintAttachmentCreated)
	s.contentEdited(ctx, nil, a.WorkItemID, a.CreatedBy)
	s.commitQuota(context.WithoutCancel(ctx), domain.QuotaReservation{AttachmentID: a.ID, QuotaID: a.QuotaID})
	return a, nil
}

// storeAttachment reserves quota for a, stores its bytes and records it.
func (s *Service) storeAttachment(ctx context.Context, a *domain.WorkItemAttachment, r io.Reader, size, limit int64) error {
	if size >= 0 {
		if err := s.quota().Reserve(ctx, a.ID, size); err != nil {
			return fmt.Errorf("reserve storage quota: %w", err)
		}
	}
	sum := sha256.New()
	n, err := s.putMedia(ctx, a.StorageKey, io.TeeReader(r, sum), size, limit, a.ContentType)
	if err != nil {
		return err
	}
	if size < 0 {
		if err := s.quota().Reserve(ctx, a.ID, n); err != nil {
			return fmt.Errorf("reserve storage quota: %w", err)
		}
	}
	a.SizeBytes, a.SHA256 = n, hex.EncodeToString(sum.Sum(nil))
	err = s.store.RecordAttachment(ctx, a)
	if err == nil {
		return nil
	}
	// A lost answer of the database doesn't say whether the attachment is there. Its
	// file must only go when it isn't.
	switch _, gerr := s.store.GetWorkItemAttachment(context.WithoutCancel(ctx), a.ID); {
	case gerr == nil:
		return nil
	case errors.Is(gerr, domain.ErrNotFound):
		return err
	default:
		return errors.Join(errRecordUnknown, err)
	}
}

// errRecordUnknown means that an attachment may or may not be recorded. If it isn't,
// its queued file is deleted later.
var errRecordUnknown = errors.New("the attachment may not be recorded")

// putMedia stores r (which yields at most limit+1 bytes) under key and
// returns its size. A body of unknown size is streamed to a store that takes
// one, else spooled to a temporary file first, so that the store learns its
// size and an oversized body is refused before anything is stored.
func (s *Service) putMedia(ctx context.Context, key string, r io.Reader, size, limit int64, ct string) (int64, error) {
	if size >= 0 {
		cr := &countingReader{r: r}
		if err := s.media.Store.Put(ctx, key, cr, size, ct); err != nil {
			return 0, fmt.Errorf("store attachment: %w", err)
		}
		return cr.n, nil
	}
	// A store that takes a body of unknown size streams it; r yields at
	// most limit+1 bytes, so an oversized body is removed again.
	if st, ok := s.media.Store.(interface{ AcceptsUnknownSize() bool }); ok && st.AcceptsUnknownSize() {
		cr := &countingReader{r: r}
		if err := s.media.Store.Put(ctx, key, cr, -1, ct); err != nil {
			return 0, fmt.Errorf("store attachment: %w", err)
		}
		if cr.n > limit {
			_ = s.media.Store.Delete(context.WithoutCancel(ctx), key)
			return 0, fmt.Errorf("%w: the limit is %d bytes", ErrAttachmentTooLarge, limit)
		}
		return cr.n, nil
	}
	tmp, err := os.CreateTemp("", "flow-attachment-*")
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
	}()
	n, err := io.Copy(tmp, r)
	if err != nil {
		return 0, fmt.Errorf("read attachment: %w", err)
	}
	if n > limit {
		return 0, fmt.Errorf("%w: the limit is %d bytes", ErrAttachmentTooLarge, limit)
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if err := s.media.Store.Put(ctx, key, tmp, n, ct); err != nil {
		return 0, fmt.Errorf("store attachment: %w", err)
	}
	return n, nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// uploadContentType is the media type of an upload that declares none: the
// one its file extension names, else what its content is sniffed as.
func uploadContentType(name string, head []byte) string {
	if byExt := mime.TypeByExtension(strings.ToLower(path.Ext(name))); byExt != "" {
		if mt, params, err := mime.ParseMediaType(byExt); err == nil && mt != "" {
			if cs := params["charset"]; cs != "" {
				return mt + "; charset=" + cs
			}
			return mt
		}
	}
	return artifactContentType(name, head)
}

// cleanFilename is a file name safe to show and to put in headers.
func cleanFilename(name string) string {
	name = path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	name = cleanText(name, 200)
	if name == "" || name == "." || name == "/" || name == ".." {
		return "file"
	}
	return name
}

// AttachSharkfinAttachment copies a Sharkfin attachment that person and Flow may
// both read into a work item attachment, so that it plays from Flow's own /media
// URLs. The caller checks that the person may write to the item. Errors are those
// of AddAttachment and checkChatAttachment, and domain.ErrValidation when
// Sharkfin does not let Flow read the attachment.
func (s *Service) AttachSharkfinAttachment(ctx context.Context, workItemID, sharkfinID, createdBy string, person domain.TokenPerson) (*domain.WorkItemAttachment, error) {
	if err := s.requireMedia(); err != nil {
		return nil, err
	}
	sharkfinID = strings.TrimSpace(sharkfinID)
	if sharkfinID == "" {
		return nil, fmt.Errorf("%w: sharkfin_attachment_id is empty", domain.ErrValidation)
	}
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, sharkfinCopyTimeout)
	defer cancel()
	f, err := s.downloadChatAttachment(ctx, person, sharkfinID)
	if err != nil {
		return nil, err
	}
	defer f.Body.Close()
	return s.AddAttachment(ctx, AddAttachmentRequest{
		WorkItemID: workItemID, Filename: f.Filename, ContentType: f.ContentType, Body: f.Body, Size: f.Size,
		CreatedBy: createdBy, Source: domain.AttachmentSourceSharkfin, SharkfinAttachmentID: sharkfinID,
	})
}

// ListAttachments returns a work item's attachments, oldest first.
func (s *Service) ListAttachments(ctx context.Context, workItemID string) ([]*domain.WorkItemAttachment, error) {
	if _, err := s.store.GetWorkItem(ctx, workItemID); err != nil {
		return nil, err
	}
	return s.store.ListWorkItemAttachments(ctx, workItemID)
}

// GetAttachment returns an attachment of a work item; domain.ErrNotFound
// when the item has none with that ID.
func (s *Service) GetAttachment(ctx context.Context, workItemID, attachmentID string) (*domain.WorkItemAttachment, error) {
	a, err := s.store.GetWorkItemAttachment(ctx, attachmentID)
	if err != nil {
		return nil, err
	}
	if a.WorkItemID != workItemID {
		return nil, fmt.Errorf("%w: attachment %s", domain.ErrNotFound, attachmentID)
	}
	return a, nil
}

// DeleteAttachment deletes an attachment of a work item and its bytes. It
// refuses with domain.ErrAttachmentInUse when a saved gate subject names the
// attachment by its digest: what was approved, or waits for approval, stays.
// actor is who deletes it.
func (s *Service) DeleteAttachment(ctx context.Context, workItemID, attachmentID, actor string) error {
	a, err := s.GetAttachment(ctx, workItemID, attachmentID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteWorkItemAttachment(ctx, a.ID); err != nil {
		return err
	}
	s.hintItem(ctx, workItemID, HintAttachmentDeleted)
	s.contentEdited(ctx, nil, workItemID, actor)
	// The database queued the file.
	s.sweepObject(ctx, a.StorageKey)
	return nil
}

// AttachmentURL returns a signed playback URL of a (relative to Flow's base
// URL) valid for ttl (the configured TTL when <= 0), and when it expires.
// disposition is "" or media.DispositionAttachment.
func (s *Service) AttachmentURL(a *domain.WorkItemAttachment, ttl time.Duration, disposition string) (string, time.Time) {
	if s.media == nil {
		return "", time.Time{}
	}
	if ttl <= 0 {
		ttl = s.media.URLTTL
	}
	return s.media.Signer.URL(a.ID, ttl, disposition)
}

// MediaObject verifies a signed playback request and returns what to serve
// and the store to serve it from. It returns media.ErrExpired or
// media.ErrBadSignature for a bad URL, domain.ErrNotFound for an attachment
// that is gone.
func (s *Service) MediaObject(ctx context.Context, attachmentID, exp, sig, disposition string) (media.Store, media.Object, error) {
	if s.media == nil {
		return nil, media.Object{}, fmt.Errorf("%w: media", domain.ErrNotFound)
	}
	if err := s.media.Signer.Verify(attachmentID, exp, sig, disposition); err != nil {
		return nil, media.Object{}, err
	}
	a, err := s.store.GetWorkItemAttachment(ctx, attachmentID)
	if err != nil {
		return nil, media.Object{}, err
	}
	e, _ := strconv.ParseInt(exp, 10, 64) // verified above
	return s.media.Store, media.Object{
		Key: a.StorageKey, ID: a.ID, Filename: a.Filename, ContentType: a.ContentType,
		ModTime: a.CreatedAt, Disposition: disposition, InlineSafe: a.InlineSafe,
		TTL: time.Unix(e, 0).Sub(s.media.Signer.Now()),
	}, nil
}
