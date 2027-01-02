// SPDX-License-Identifier: Apache-2.0
package sqlquery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// mediaDeleteBatch is how many parts of an object are deleted per transaction, so
// that SQLite's other writers don't wait long.
const mediaDeleteBatch = 16

// AttachmentUploads implements domain.AttachmentUploadStore and
// domain.MediaObjectStore for both backends.
type AttachmentUploads struct {
	DB       *sql.DB
	Postgres bool
	IsUnique func(error) bool
}

func (s AttachmentUploads) bind(q string) string {
	if s.Postgres {
		return dollarBind(q)
	}
	return q
}

// millis is t as the tables have it: 0 for no time.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func fromMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms).UTC()
}

func (s AttachmentUploads) tx(ctx context.Context, what string, fn func(tx *sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// affected runs a statement and returns how many rows it changed.
func (s AttachmentUploads) affected(ctx context.Context, db Execer, query string, args ...any) (int64, error) {
	res, err := db.ExecContext(ctx, s.bind(query), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

const attachmentUploadColumns = `id, work_item_id, filename, content_type, size_bytes, staging_key, declared_sha256, quota_id,
	created_by, created_ms, commit_by_ms, attachment_id`

// CreateAttachmentUpload stores u.
func (s AttachmentUploads) CreateAttachmentUpload(ctx context.Context, u *domain.AttachmentUpload) error {
	_, err := s.DB.ExecContext(ctx, s.bind(`INSERT INTO attachment_uploads (`+attachmentUploadColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		u.ID, u.WorkItemID, u.Filename, u.ContentType, u.SizeBytes, u.StagingKey, u.DeclaredSHA256, u.QuotaID,
		u.CreatedBy, millis(u.CreatedAt), millis(u.CommitBy), u.AttachmentID)
	if err != nil {
		if s.IsUnique(err) {
			return fmt.Errorf("%w: upload %s", domain.ErrAlreadyExists, u.ID)
		}
		return fmt.Errorf("create attachment upload: %w", err)
	}
	return nil
}

// GetAttachmentUpload returns an upload.
func (s AttachmentUploads) GetAttachmentUpload(ctx context.Context, id string) (*domain.AttachmentUpload, error) {
	var u domain.AttachmentUpload
	var created, commitBy int64
	err := s.DB.QueryRowContext(ctx, s.bind(`SELECT `+attachmentUploadColumns+` FROM attachment_uploads WHERE id = ?`), id).Scan(
		&u.ID, &u.WorkItemID, &u.Filename, &u.ContentType, &u.SizeBytes, &u.StagingKey, &u.DeclaredSHA256, &u.QuotaID,
		&u.CreatedBy, &created, &commitBy, &u.AttachmentID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: upload %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get attachment upload: %w", err)
	}
	u.CreatedAt, u.CommitBy = fromMillis(created), fromMillis(commitBy)
	return &u, nil
}

// DeleteAttachmentUpload forgets a pending upload.
func (s AttachmentUploads) DeleteAttachmentUpload(ctx context.Context, id string) error {
	if _, err := s.affected(ctx, s.DB, `DELETE FROM attachment_uploads WHERE id = ? AND attachment_id = ''`, id); err != nil {
		return fmt.Errorf("delete attachment upload: %w", err)
	}
	return nil
}

func (s AttachmentUploads) count(ctx context.Context, query string, args ...any) (int, error) {
	var n int
	if err := s.DB.QueryRowContext(ctx, s.bind(query), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count attachment uploads: %w", err)
	}
	return n, nil
}

// CountPendingUploads counts the pending uploads of a work item.
func (s AttachmentUploads) CountPendingUploads(ctx context.Context, workItemID string) (int, error) {
	return s.count(ctx, `SELECT COUNT(*) FROM attachment_uploads WHERE work_item_id = ? AND attachment_id = ''`, workItemID)
}

// CountUploadsSince counts what createdBy started since then.
func (s AttachmentUploads) CountUploadsSince(ctx context.Context, createdBy string, since time.Time) (int, error) {
	return s.count(ctx, `SELECT COUNT(*) FROM attachment_uploads WHERE created_by = ? AND created_ms > ?`, createdBy, millis(since))
}

// CommitAttachmentUpload turns a pending upload into a.
func (s AttachmentUploads) CommitAttachmentUpload(ctx context.Context, uploadID string, a *domain.WorkItemAttachment, now, stagingAgain time.Time) error {
	return s.tx(ctx, "commit attachment upload", func(tx *sql.Tx) error {
		// The item first, in the order in which its deletion locks them.
		if err := s.lockItem(ctx, tx, a.WorkItemID); err != nil {
			return err
		}
		var staging string
		err := tx.QueryRowContext(ctx, s.bind(`UPDATE attachment_uploads SET attachment_id = ?
			WHERE id = ? AND attachment_id = '' AND commit_by_ms > ? RETURNING staging_key`), a.ID, uploadID, millis(now)).Scan(&staging)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.ErrUploadSettled
		}
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, a); err != nil {
			return err
		}
		return s.queue(ctx, tx, domain.ObjectDeletion{StorageKey: staging, AgainAt: stagingAgain})
	})
}

// RecordAttachment stores a and takes its object out of the queue.
func (s AttachmentUploads) RecordAttachment(ctx context.Context, a *domain.WorkItemAttachment) error {
	return s.tx(ctx, "record attachment", func(tx *sql.Tx) error {
		if err := s.lockItem(ctx, tx, a.WorkItemID); err != nil {
			return err
		}
		return s.record(ctx, tx, a)
	})
}

// lockItem keeps a work item from being deleted until tx ends.
func (s AttachmentUploads) lockItem(ctx context.Context, tx *sql.Tx, id string) error {
	query := `SELECT 1 FROM work_items WHERE id = ?`
	if s.Postgres {
		query += ` FOR KEY SHARE`
	}
	var found int
	err := tx.QueryRowContext(ctx, s.bind(query), id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: work item %s", domain.ErrNotFound, id)
	}
	return err
}

func (s AttachmentUploads) record(ctx context.Context, tx *sql.Tx, a *domain.WorkItemAttachment) error {
	// An attempt that failed may still have deleted the object.
	n, err := s.affected(ctx, tx, `DELETE FROM object_deletions WHERE storage_key = ? AND claimed_ms = 0 AND attempts = 0`, a.StorageKey)
	if err != nil {
		return err
	}
	if n == 0 {
		return domain.ErrObjectLost
	}
	return s.InsertAttachment(ctx, tx, a)
}

// InsertAttachment stores a.
func (s AttachmentUploads) InsertAttachment(ctx context.Context, db Execer, a *domain.WorkItemAttachment) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	a.CreatedAt = domain.NormalizeTimestamp(a.CreatedAt)
	_, err := db.ExecContext(ctx, s.bind(`INSERT INTO work_item_attachments (id, work_item_id, filename, content_type, size_bytes, storage_key,
		sharkfin_attachment_id, source, created_by, created_at, sha256, inline_safe, quota_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		a.ID, a.WorkItemID, a.Filename, a.ContentType, a.SizeBytes, a.StorageKey,
		a.SharkfinAttachmentID, a.Source, a.CreatedBy, a.CreatedAt, a.SHA256, a.InlineSafe, a.QuotaID)
	if err != nil {
		if s.IsUnique(err) {
			return fmt.Errorf("%w: attachment %s", domain.ErrAlreadyExists, a.ID)
		}
		return fmt.Errorf("create work item attachment: %w", err)
	}
	return nil
}

// ExpireAttachmentUploads gives up the uploads that nobody committed in time.
func (s AttachmentUploads) ExpireAttachmentUploads(ctx context.Context, now, stagingAgain, committedBefore time.Time) (expired int, err error) {
	err = s.tx(ctx, "expire attachment uploads", func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, s.bind(`DELETE FROM attachment_uploads
			WHERE commit_by_ms <= ? AND attachment_id = '' RETURNING staging_key, quota_id`), millis(now))
		if err != nil {
			return err
		}
		var gone []domain.ObjectDeletion
		for rows.Next() {
			d := domain.ObjectDeletion{AgainAt: stagingAgain}
			if err := rows.Scan(&d.StorageKey, &d.QuotaID); err != nil {
				_ = rows.Close()
				return err
			}
			gone = append(gone, d)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, d := range gone {
			if err := s.queue(ctx, tx, d); err != nil {
				return err
			}
		}
		expired = len(gone)
		_, err = s.affected(ctx, tx, `DELETE FROM attachment_uploads WHERE commit_by_ms <= ? AND attachment_id <> ''`, millis(committedBefore))
		return err
	})
	if err != nil {
		return 0, err
	}
	return expired, nil
}

// ExpireAttachmentUpload makes a pending upload due.
func (s AttachmentUploads) ExpireAttachmentUpload(ctx context.Context, id string) error {
	if _, err := s.affected(ctx, s.DB, `UPDATE attachment_uploads SET commit_by_ms = 0 WHERE id = ? AND attachment_id = ''`, id); err != nil {
		return fmt.Errorf("expire attachment upload: %w", err)
	}
	return nil
}

// ListReservedAttachments returns reservations to commit.
func (s AttachmentUploads) ListReservedAttachments(ctx context.Context, limit int) ([]domain.QuotaReservation, error) {
	rows, err := s.DB.QueryContext(ctx, s.bind(`SELECT id, quota_id FROM work_item_attachments
		WHERE quota_id <> '' AND NOT quota_committed ORDER BY id LIMIT ?`), limit)
	if err != nil {
		return nil, fmt.Errorf("list reserved attachments: %w", err)
	}
	defer rows.Close()
	var out []domain.QuotaReservation
	for rows.Next() {
		var r domain.QuotaReservation
		if err := rows.Scan(&r.AttachmentID, &r.QuotaID); err != nil {
			return nil, fmt.Errorf("list reserved attachments: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetAttachmentQuotaCommitted records that a reservation is committed.
func (s AttachmentUploads) SetAttachmentQuotaCommitted(ctx context.Context, id string) error {
	if _, err := s.affected(ctx, s.DB, `UPDATE work_item_attachments SET quota_committed = TRUE WHERE id = ?`, id); err != nil {
		return fmt.Errorf("set attachment quota committed: %w", err)
	}
	return nil
}

// QueueObjectDeletion adds or replaces a deletion.
func (s AttachmentUploads) QueueObjectDeletion(ctx context.Context, d domain.ObjectDeletion) error {
	if err := s.queue(ctx, s.DB, d); err != nil {
		return fmt.Errorf("queue object deletion: %w", err)
	}
	return nil
}

func (s AttachmentUploads) queue(ctx context.Context, db Execer, d domain.ObjectDeletion) error {
	_, err := s.affected(ctx, db, `INSERT INTO object_deletions (storage_key, quota_id, not_before_ms, again_ms) VALUES (?, ?, ?, ?)
		ON CONFLICT (storage_key) DO UPDATE SET quota_id = excluded.quota_id, not_before_ms = excluded.not_before_ms, again_ms = excluded.again_ms`,
		d.StorageKey, d.QuotaID, millis(d.NotBefore), millis(d.AgainAt))
	return err
}

// ClaimObjectDeletions returns due deletions that nobody else works on.
func (s AttachmentUploads) ClaimObjectDeletions(ctx context.Context, key string, now time.Time, lease time.Duration, limit int) ([]domain.ObjectDeletion, error) {
	due, args := `not_before_ms <= ? AND claimed_ms <= ?`, []any{millis(now.Add(lease)), millis(now), millis(now)}
	if key != "" {
		due, args = due+` AND storage_key = ?`, append(args, key)
	}
	pick := `SELECT storage_key FROM object_deletions WHERE ` + due + ` ORDER BY not_before_ms LIMIT ?`
	if s.Postgres {
		pick += ` FOR UPDATE SKIP LOCKED`
	}
	rows, err := s.DB.QueryContext(ctx, s.bind(`UPDATE object_deletions SET claimed_ms = ? WHERE storage_key IN (`+pick+`)
		RETURNING storage_key, quota_id, not_before_ms, again_ms, attempts`), append(args, limit)...)
	if err != nil {
		return nil, fmt.Errorf("claim object deletions: %w", err)
	}
	defer rows.Close()
	var out []domain.ObjectDeletion
	for rows.Next() {
		var d domain.ObjectDeletion
		var notBefore, again int64
		if err := rows.Scan(&d.StorageKey, &d.QuotaID, &notBefore, &again, &d.Attempts); err != nil {
			return nil, fmt.Errorf("claim object deletions: %w", err)
		}
		d.NotBefore, d.AgainAt = fromMillis(notBefore), fromMillis(again)
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim object deletions: %w", err)
	}
	return out, nil
}

// FinishObjectDeletion forgets a deletion, or keeps it until AgainAt.
func (s AttachmentUploads) FinishObjectDeletion(ctx context.Context, d domain.ObjectDeletion, now time.Time) error {
	query, args := `DELETE FROM object_deletions WHERE storage_key = ?`, []any{d.StorageKey}
	if d.AgainAt.After(now) {
		query = `UPDATE object_deletions SET quota_id = '', not_before_ms = again_ms, again_ms = 0, claimed_ms = 0, attempts = 0 WHERE storage_key = ?`
	}
	if _, err := s.affected(ctx, s.DB, query, args...); err != nil {
		return fmt.Errorf("finish object deletion: %w", err)
	}
	return nil
}

// RetryObjectDeletion puts a deletion back.
func (s AttachmentUploads) RetryObjectDeletion(ctx context.Context, key string, notBefore time.Time) error {
	if _, err := s.affected(ctx, s.DB, `UPDATE object_deletions SET attempts = attempts + 1, claimed_ms = 0, not_before_ms = ? WHERE storage_key = ?`,
		millis(notBefore), key); err != nil {
		return fmt.Errorf("retry object deletion: %w", err)
	}
	return nil
}

// BeginMediaObject starts an object.
func (s AttachmentUploads) BeginMediaObject(ctx context.Context, key string) error {
	if err := s.DeleteMediaObject(ctx, key); err != nil {
		return err
	}
	if _, err := s.affected(ctx, s.DB, `INSERT INTO media_objects (storage_key) VALUES (?)`, key); err != nil {
		return fmt.Errorf("begin media object: %w", err)
	}
	return nil
}

// AppendMediaPart stores a part.
func (s AttachmentUploads) AppendMediaPart(ctx context.Context, key string, seq int64, data []byte) error {
	if _, err := s.affected(ctx, s.DB, `INSERT INTO media_object_parts (storage_key, seq, data) VALUES (?, ?, ?)`, key, seq, data); err != nil {
		return fmt.Errorf("store media part: %w", err)
	}
	return nil
}

// FinishMediaObject makes the object readable.
func (s AttachmentUploads) FinishMediaObject(ctx context.Context, key string, size int64) error {
	n, err := s.affected(ctx, s.DB, `UPDATE media_objects SET size_bytes = ? WHERE storage_key = ?`, size, key)
	if err != nil {
		return fmt.Errorf("finish media object: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("finish media object: %w: %s", domain.ErrNotFound, key)
	}
	return nil
}

// MediaObjectSize returns the size of a finished object.
func (s AttachmentUploads) MediaObjectSize(ctx context.Context, key string) (int64, error) {
	var size int64
	err := s.DB.QueryRowContext(ctx, s.bind(`SELECT size_bytes FROM media_objects WHERE storage_key = ? AND size_bytes IS NOT NULL`), key).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: media object %s", domain.ErrNotFound, key)
	}
	if err != nil {
		return 0, fmt.Errorf("get media object: %w", err)
	}
	return size, nil
}

// ReadMediaPart returns a part.
func (s AttachmentUploads) ReadMediaPart(ctx context.Context, key string, seq int64) ([]byte, error) {
	var data []byte
	err := s.DB.QueryRowContext(ctx, s.bind(`SELECT data FROM media_object_parts WHERE storage_key = ? AND seq = ?`), key, seq).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: part %d of media object %s", domain.ErrNotFound, seq, key)
	}
	if err != nil {
		return nil, fmt.Errorf("read media part: %w", err)
	}
	return data, nil
}

// DeleteMediaObject removes the object, its parts first, so that a deletion that
// was interrupted can go on.
func (s AttachmentUploads) DeleteMediaObject(ctx context.Context, key string) error {
	if _, err := s.affected(ctx, s.DB, `UPDATE media_objects SET size_bytes = NULL WHERE storage_key = ?`, key); err != nil {
		return fmt.Errorf("delete media object: %w", err)
	}
	for {
		n, err := s.affected(ctx, s.DB, `DELETE FROM media_object_parts WHERE storage_key = ? AND seq IN
			(SELECT seq FROM media_object_parts WHERE storage_key = ? ORDER BY seq LIMIT ?)`, key, key, mediaDeleteBatch)
		if err != nil {
			return fmt.Errorf("delete media object: %w", err)
		}
		if n < mediaDeleteBatch {
			break
		}
	}
	if _, err := s.affected(ctx, s.DB, `DELETE FROM media_objects WHERE storage_key = ?`, key); err != nil {
		return fmt.Errorf("delete media object: %w", err)
	}
	return nil
}
