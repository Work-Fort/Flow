// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"time"
)

// Sources of a work item attachment.
const (
	// AttachmentSourceUpload is a file uploaded to Flow.
	AttachmentSourceUpload = "upload"
	// AttachmentSourceSharkfin is a copy of a Sharkfin attachment.
	AttachmentSourceSharkfin = "sharkfin"
	// AttachmentSourceNexus is a copy of an artifact of a Nexus job.
	AttachmentSourceNexus = "nexus"
)

// ErrAttachmentInUse means an attachment cannot be deleted, because a saved
// approval subject names it.
var ErrAttachmentInUse = errors.New("attachment is what a gate approval is for")

// Kinds of a work item comment.
const (
	CommentKindComment = "comment"
	CommentKindReview  = "review"
	CommentKindSystem  = "system"
)

// WorkItemAttachment is a file attached to a work item. Flow keeps its bytes
// in its media store under StorageKey.
type WorkItemAttachment struct {
	ID          string
	WorkItemID  string
	Filename    string
	ContentType string
	SizeBytes   int64
	StorageKey  string
	// SHA256 is the lowercase hex digest of the bytes; empty for attachments
	// stored before Flow recorded it, and for direct uploads, whose bytes Flow never
	// sees.
	SHA256 string
	// InlineSafe is whether Flow saw from the bytes that the file is a picture
	// that a browser may show in place. ContentType alone is only a claim.
	InlineSafe bool
	// QuotaID names the storage quota reservation of the file, or is empty.
	QuotaID string
	// SharkfinAttachmentID is the Sharkfin attachment it was copied from.
	SharkfinAttachmentID string
	Source               string
	CreatedBy            string
	CreatedAt            time.Time
}

// WorkItemComment is a comment in a work item's discussion.
type WorkItemComment struct {
	ID                string
	WorkItemID        string
	AuthorPrincipal   string
	AuthorDisplayName string
	Body              string
	// AttachmentIDs are work item attachments shown with the comment.
	AttachmentIDs []string
	Kind          string
	CreatedAt     time.Time
	EditedAt      *time.Time
	// DeletedAt is set on a deleted comment, which keeps its place.
	DeletedAt *time.Time
	// SharkfinChannel and SharkfinMessageID name the Sharkfin message that the
	// comment's notice became. Empty and 0 when none was posted.
	SharkfinChannel   string
	SharkfinMessageID int64
}

// WorkItemMediaStore persists work item attachments and comments.
type WorkItemMediaStore interface {
	// CreateWorkItemAttachment stores a.
	CreateWorkItemAttachment(ctx context.Context, a *WorkItemAttachment) error
	// GetWorkItemAttachment returns ErrNotFound when there is none.
	GetWorkItemAttachment(ctx context.Context, id string) (*WorkItemAttachment, error)
	// ListWorkItemAttachments returns an item's attachments, oldest first.
	ListWorkItemAttachments(ctx context.Context, workItemID string) ([]*WorkItemAttachment, error)
	// DeleteWorkItemAttachment returns ErrNotFound when there is none, and
	// ErrAttachmentInUse when the ref of a gate subject of its item is the
	// attachment's SHA-256 digest. An attachment without a recorded digest is
	// kept as long as its item has a subject whose ref is such a digest.
	DeleteWorkItemAttachment(ctx context.Context, id string) error

	// CreateWorkItemComment stores c.
	CreateWorkItemComment(ctx context.Context, c *WorkItemComment) error
	// GetWorkItemComment returns ErrNotFound when there is none.
	GetWorkItemComment(ctx context.Context, id string) (*WorkItemComment, error)
	// ListWorkItemComments returns an item's comments, oldest first,
	// deleted ones included.
	ListWorkItemComments(ctx context.Context, workItemID string) ([]*WorkItemComment, error)
	// UpdateWorkItemComment replaces the body, attachment IDs, EditedAt and
	// DeletedAt of c. It returns ErrNotFound when there is none.
	UpdateWorkItemComment(ctx context.Context, c *WorkItemComment) error
	// SetWorkItemCommentNotice records the Sharkfin message of a comment's
	// notice. It returns ErrNotFound when there is no such comment.
	SetWorkItemCommentNotice(ctx context.Context, id, channel string, messageID int64) error
}
