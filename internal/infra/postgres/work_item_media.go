// SPDX-License-Identifier: Apache-2.0
package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlquery"
)

const workItemAttachmentColumns = `id, work_item_id, filename, content_type, size_bytes, storage_key,
	sharkfin_attachment_id, source, created_by, created_at, sha256`

const workItemCommentColumns = `id, work_item_id, author_principal, author_display_name, body, attachment_ids,
	kind, created_at, edited_at, deleted_at, sharkfin_channel, sharkfin_message_id`

// CreateWorkItemAttachment stores a.
func (s *Store) CreateWorkItemAttachment(ctx context.Context, a *domain.WorkItemAttachment) error {
	if a.CreatedAt.IsZero() {
		a.CreatedAt = time.Now()
	}
	a.CreatedAt = domain.NormalizeTimestamp(a.CreatedAt)
	_, err := s.db.ExecContext(ctx, q(`INSERT INTO work_item_attachments (`+workItemAttachmentColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		a.ID, a.WorkItemID, a.Filename, a.ContentType, a.SizeBytes, a.StorageKey,
		a.SharkfinAttachmentID, a.Source, a.CreatedBy, a.CreatedAt, a.SHA256)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: attachment %s", domain.ErrAlreadyExists, a.ID)
		}
		return fmt.Errorf("create work item attachment: %w", err)
	}
	return nil
}

func scanWorkItemAttachment(row interface{ Scan(...any) error }) (*domain.WorkItemAttachment, error) {
	var a domain.WorkItemAttachment
	if err := row.Scan(&a.ID, &a.WorkItemID, &a.Filename, &a.ContentType, &a.SizeBytes, &a.StorageKey,
		&a.SharkfinAttachmentID, &a.Source, &a.CreatedBy, &a.CreatedAt, &a.SHA256); err != nil {
		return nil, err
	}
	a.CreatedAt = a.CreatedAt.UTC()
	return &a, nil
}

// GetWorkItemAttachment returns an attachment.
func (s *Store) GetWorkItemAttachment(ctx context.Context, id string) (*domain.WorkItemAttachment, error) {
	a, err := scanWorkItemAttachment(s.db.QueryRowContext(ctx,
		q(`SELECT `+workItemAttachmentColumns+` FROM work_item_attachments WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: attachment %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get work item attachment: %w", err)
	}
	return a, nil
}

// ListWorkItemAttachments returns an item's attachments, oldest first.
func (s *Store) ListWorkItemAttachments(ctx context.Context, workItemID string) ([]*domain.WorkItemAttachment, error) {
	rows, err := s.db.QueryContext(ctx, q(`SELECT `+workItemAttachmentColumns+` FROM work_item_attachments
		WHERE work_item_id = ? ORDER BY created_at, id`), workItemID)
	if err != nil {
		return nil, fmt.Errorf("list work item attachments: %w", err)
	}
	defer rows.Close()
	out := []*domain.WorkItemAttachment{}
	for rows.Next() {
		a, err := scanWorkItemAttachment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work item attachment: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteWorkItemAttachment deletes an attachment that no gate subject names.
func (s *Store) DeleteWorkItemAttachment(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()
	// Entering a gate locks the item too, so its subject is seen below.
	if _, err := tx.ExecContext(ctx, q(`SELECT 1 FROM work_items WHERE id = (SELECT work_item_id FROM work_item_attachments WHERE id = ?) FOR UPDATE`), id); err != nil {
		return fmt.Errorf("delete work item attachment: %w", err)
	}
	res, err := tx.ExecContext(ctx, q(`DELETE FROM work_item_attachments WHERE id = ? AND `+sqlquery.AttachmentUnused), id)
	if err != nil {
		return fmt.Errorf("delete work item attachment: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("delete work item attachment: %w", err)
	}
	if n == 0 {
		var found int
		err := tx.QueryRowContext(ctx, q(`SELECT 1 FROM work_item_attachments WHERE id = ?`), id).Scan(&found)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: attachment %s", domain.ErrNotFound, id)
		}
		if err != nil {
			return fmt.Errorf("delete work item attachment: %w", err)
		}
		return fmt.Errorf("%w: attachment %s", domain.ErrAttachmentInUse, id)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
}

func encodeCommentAttachments(ids []string) (string, error) {
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return "", fmt.Errorf("encode comment attachments: %w", err)
	}
	return string(b), nil
}

func optionalTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return domain.NormalizeTimestamp(*t)
}

// CreateWorkItemComment stores c.
func (s *Store) CreateWorkItemComment(ctx context.Context, c *domain.WorkItemComment) error {
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	c.CreatedAt = domain.NormalizeTimestamp(c.CreatedAt)
	if c.Kind == "" {
		c.Kind = domain.CommentKindComment
	}
	ids, err := encodeCommentAttachments(c.AttachmentIDs)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, q(`INSERT INTO work_item_comments (`+workItemCommentColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
		c.ID, c.WorkItemID, c.AuthorPrincipal, c.AuthorDisplayName, c.Body, ids, c.Kind, c.CreatedAt,
		optionalTime(c.EditedAt), optionalTime(c.DeletedAt), c.SharkfinChannel, c.SharkfinMessageID)
	if err != nil {
		if isUniqueViolation(err) {
			return fmt.Errorf("%w: comment %s", domain.ErrAlreadyExists, c.ID)
		}
		return fmt.Errorf("create work item comment: %w", err)
	}
	return nil
}

func scanWorkItemComment(row interface{ Scan(...any) error }) (*domain.WorkItemComment, error) {
	var (
		c               domain.WorkItemComment
		ids             string
		edited, deleted sql.NullTime
	)
	if err := row.Scan(&c.ID, &c.WorkItemID, &c.AuthorPrincipal, &c.AuthorDisplayName, &c.Body, &ids,
		&c.Kind, &c.CreatedAt, &edited, &deleted, &c.SharkfinChannel, &c.SharkfinMessageID); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(ids), &c.AttachmentIDs); err != nil {
		return nil, fmt.Errorf("decode comment attachments: %w", err)
	}
	if len(c.AttachmentIDs) == 0 {
		c.AttachmentIDs = nil
	}
	c.CreatedAt = c.CreatedAt.UTC()
	if edited.Valid {
		t := edited.Time.UTC()
		c.EditedAt = &t
	}
	if deleted.Valid {
		t := deleted.Time.UTC()
		c.DeletedAt = &t
	}
	return &c, nil
}

// GetWorkItemComment returns a comment.
func (s *Store) GetWorkItemComment(ctx context.Context, id string) (*domain.WorkItemComment, error) {
	c, err := scanWorkItemComment(s.db.QueryRowContext(ctx,
		q(`SELECT `+workItemCommentColumns+` FROM work_item_comments WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: comment %s", domain.ErrNotFound, id)
	}
	if err != nil {
		return nil, fmt.Errorf("get work item comment: %w", err)
	}
	return c, nil
}

// ListWorkItemComments returns an item's comments, oldest first.
func (s *Store) ListWorkItemComments(ctx context.Context, workItemID string) ([]*domain.WorkItemComment, error) {
	rows, err := s.db.QueryContext(ctx, q(`SELECT `+workItemCommentColumns+` FROM work_item_comments
		WHERE work_item_id = ? ORDER BY created_at, id`), workItemID)
	if err != nil {
		return nil, fmt.Errorf("list work item comments: %w", err)
	}
	defer rows.Close()
	out := []*domain.WorkItemComment{}
	for rows.Next() {
		c, err := scanWorkItemComment(rows)
		if err != nil {
			return nil, fmt.Errorf("scan work item comment: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpdateWorkItemComment replaces a comment's body, attachments, edited_at
// and deleted_at.
func (s *Store) UpdateWorkItemComment(ctx context.Context, c *domain.WorkItemComment) error {
	ids, err := encodeCommentAttachments(c.AttachmentIDs)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, q(`UPDATE work_item_comments SET body = ?, attachment_ids = ?, edited_at = ?, deleted_at = ?
		WHERE id = ?`), c.Body, ids, optionalTime(c.EditedAt), optionalTime(c.DeletedAt), c.ID)
	if err != nil {
		return fmt.Errorf("update work item comment: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("update work item comment: %w", err)
	} else if n == 0 {
		return fmt.Errorf("%w: comment %s", domain.ErrNotFound, c.ID)
	}
	return nil
}

// SetWorkItemCommentNotice records the Sharkfin message of a comment's notice.
func (s *Store) SetWorkItemCommentNotice(ctx context.Context, id, channel string, messageID int64) error {
	res, err := s.db.ExecContext(ctx, q(`UPDATE work_item_comments SET sharkfin_channel = ?, sharkfin_message_id = ? WHERE id = ?`),
		channel, messageID, id)
	if err != nil {
		return fmt.Errorf("set work item comment notice: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("set work item comment notice: %w", err)
	} else if n == 0 {
		return fmt.Errorf("%w: comment %s", domain.ErrNotFound, id)
	}
	return nil
}
