// SPDX-License-Identifier: Apache-2.0
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
)

// Attachment is a file attached to a work item, with signed playback URLs
// (relative to Flow's base URL) that need no Authorization.
type Attachment struct {
	ID                   string    `json:"id"`
	WorkItemID           string    `json:"work_item_id"`
	Filename             string    `json:"filename"`
	ContentType          string    `json:"content_type"`
	SizeBytes            int64     `json:"size_bytes"`
	Source               string    `json:"source"`
	SharkfinAttachmentID string    `json:"sharkfin_attachment_id,omitempty"`
	CreatedBy            string    `json:"created_by,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	URL                  string    `json:"url,omitempty"`
	DownloadURL          string    `json:"download_url,omitempty"`
	URLExpiresAt         time.Time `json:"url_expires_at,omitzero"`
}

// UnmarshalJSON reads a workfort.flow.v1.WorkItemAttachment, whose size_bytes
// is a string, and Flow's hand-written form, where it is a number.
func (a *Attachment) UnmarshalJSON(b []byte) error {
	var p flowv1.WorkItemAttachment
	if err := wire.Unmarshal(b, &p); err != nil {
		return err
	}
	*a = attachmentFromProto(&p)
	return nil
}

func attachmentFromProto(p *flowv1.WorkItemAttachment) Attachment {
	a := Attachment{
		ID: p.GetId(), WorkItemID: p.GetWorkItemId(), Filename: p.GetFilename(), ContentType: p.GetContentType(),
		SizeBytes: p.GetSizeBytes(), Source: p.GetSource(), SharkfinAttachmentID: p.GetSharkfinAttachmentId(),
		CreatedBy: p.GetCreatedBy(), URL: p.GetUrl(), DownloadURL: p.GetDownloadUrl(),
	}
	if p.GetCreatedAt() != nil {
		a.CreatedAt = p.GetCreatedAt().AsTime()
	}
	if p.GetUrlExpiresAt() != nil {
		a.URLExpiresAt = p.GetUrlExpiresAt().AsTime()
	}
	return a
}

// Comment is a comment in a work item's discussion.
type Comment struct {
	ID                string       `json:"id"`
	WorkItemID        string       `json:"work_item_id"`
	AuthorPrincipal   string       `json:"author_principal"`
	AuthorDisplayName string       `json:"author_display_name,omitempty"`
	Body              string       `json:"body"`
	AttachmentIDs     []string     `json:"attachment_ids"`
	Attachments       []Attachment `json:"attachments,omitempty"`
	Kind              string       `json:"kind"`
	CreatedAt         time.Time    `json:"created_at"`
	EditedAt          *time.Time   `json:"edited_at,omitempty"`
	DeletedAt         *time.Time   `json:"deleted_at,omitempty"`
	Deleted           bool         `json:"deleted"`
	// SharkfinNotice is set on a comment whose notice was posted, and in the
	// answer to creating one whose notice failed.
	SharkfinNotice *CommentNotice `json:"sharkfin_notice,omitempty"`
}

// CommentNotice is the Sharkfin message that a comment's notice became. Mentions
// and Error are only in the answer to creating the comment.
type CommentNotice struct {
	Channel   string   `json:"channel,omitempty"`
	MessageID int64    `json:"message_id,omitempty"`
	Mentions  []string `json:"mentions,omitempty"`
	Error     string   `json:"error,omitempty"`
}

// CommentInput creates a comment.
type CommentInput struct {
	Body          string   `json:"body,omitempty"`
	AttachmentIDs []string `json:"attachment_ids,omitempty"`
	Kind          string   `json:"kind,omitempty"`
	// NotifySharkfin defaults to true when nil.
	NotifySharkfin *bool `json:"notify_sharkfin,omitempty"`
}

func itemPath(itemID, rest string) string {
	return "/v1/items/" + url.PathEscape(itemID) + rest
}

// ListAttachments returns a work item's attachments, oldest first.
func (c *APIClient) ListAttachments(ctx context.Context, itemID string) ([]Attachment, error) {
	body, err := c.DoJSON(ctx, http.MethodGet, itemPath(itemID, "/attachments"), nil, nil)
	if err != nil {
		return nil, err
	}
	out := []Attachment{}
	// Earlier Flow releases answer with a bare array instead of the Proto type.
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("[")) {
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, fmt.Errorf("decode response: %w", err)
		}
		return out, nil
	}
	var res flowv1.ListWorkItemAttachmentsResponse
	if err := wire.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("the answer is not a ListWorkItemAttachmentsResponse: %w", err)
	}
	for _, p := range res.GetAttachments() {
		out = append(out, attachmentFromProto(p))
	}
	return out, nil
}

// GetAttachment returns one attachment of a work item, with fresh signed URLs.
func (c *APIClient) GetAttachment(ctx context.Context, itemID, attachmentID string) (*Attachment, error) {
	var out Attachment
	if _, err := c.DoJSON(ctx, http.MethodGet, itemPath(itemID, "/attachments/"+url.PathEscape(attachmentID)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OpenAttachment opens the bytes of a, from GetAttachment or ListAttachments,
// through its signed download URL. ctx bounds the download; the caller closes
// the reader.
func (c *APIClient) OpenAttachment(ctx context.Context, a *Attachment) (io.ReadCloser, error) {
	// The URL is relative to Flow's base URL. Anything else could send the
	// caller's credentials to another host.
	if !strings.HasPrefix(a.DownloadURL, "/") {
		return nil, fmt.Errorf("attachment %s has no download URL relative to Flow", a.ID)
	}
	resp, err := c.Stream(ctx, a.DownloadURL, "*/*")
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("download attachment %s: unexpected status %d", a.ID, resp.StatusCode)
	}
	return resp.Body, nil
}

// UploadAttachment streams a file to a work item as an attachment; size is
// -1 when unknown.
func (c *APIClient) UploadAttachment(ctx context.Context, itemID, filename, contentType string, r io.Reader, size int64) (*Attachment, error) {
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.baseURL+itemPath(itemID, "/attachments")+"?filename="+url.QueryEscape(filename), r)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	if c.opts != nil && c.opts.ClientCert == "" {
		tok, err := c.opts.ReadToken()
		if err != nil {
			return nil, err
		}
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
	}
	hc := *c.httpClient
	hc.Timeout = 0 // the caller's context bounds the upload
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upload %s: %w", filename, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return nil, apiErrorFrom(resp.StatusCode, body)
	}
	var out Attachment
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return &out, nil
}

// AttachSharkfinAttachment copies a Sharkfin attachment to a work item.
func (c *APIClient) AttachSharkfinAttachment(ctx context.Context, itemID, sharkfinAttachmentID string) (*Attachment, error) {
	var out Attachment
	in := map[string]string{"sharkfin_attachment_id": sharkfinAttachmentID}
	if _, err := c.DoJSON(ctx, http.MethodPost, itemPath(itemID, "/attachments"), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAttachment deletes a work item attachment.
func (c *APIClient) DeleteAttachment(ctx context.Context, itemID, attachmentID string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, itemPath(itemID, "/attachments/"+url.PathEscape(attachmentID)), nil, nil)
	return err
}

// ListComments returns a work item's discussion, oldest first.
func (c *APIClient) ListComments(ctx context.Context, itemID string) ([]Comment, error) {
	var out []Comment
	if _, err := c.DoJSON(ctx, http.MethodGet, itemPath(itemID, "/comments"), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// CreateComment comments on a work item.
func (c *APIClient) CreateComment(ctx context.Context, itemID string, in CommentInput) (*Comment, error) {
	var out Comment
	if _, err := c.DoJSON(ctx, http.MethodPost, itemPath(itemID, "/comments"), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateComment replaces a comment's body.
func (c *APIClient) UpdateComment(ctx context.Context, itemID, commentID, body string) (*Comment, error) {
	var out Comment
	in := map[string]string{"body": body}
	if _, err := c.DoJSON(ctx, http.MethodPatch, itemPath(itemID, "/comments/"+url.PathEscape(commentID)), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteComment marks a comment deleted.
func (c *APIClient) DeleteComment(ctx context.Context, itemID, commentID string) (*Comment, error) {
	var out Comment
	if _, err := c.DoJSON(ctx, http.MethodDelete, itemPath(itemID, "/comments/"+url.PathEscape(commentID)), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
