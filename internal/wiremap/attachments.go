// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// AttachmentURLs are the signed URLs of an attachment. The zero value is none.
type AttachmentURLs struct {
	Inline, Download string
	ExpiresAt        time.Time
}

// WorkItemAttachmentToProto returns the wire form of a with its signed URLs.
// The uploader sends the content type, which SQLite stores also when it isn't
// UTF-8. Protobuf refuses such text, so that one file would break the whole
// list: invalid bytes are replaced.
func WorkItemAttachmentToProto(a *domain.WorkItemAttachment, u AttachmentURLs) *flowv1.WorkItemAttachment {
	return &flowv1.WorkItemAttachment{
		Id: a.ID, WorkItemId: a.WorkItemID, Filename: a.Filename, ContentType: strings.ToValidUTF8(a.ContentType, "\uFFFD"),
		SizeBytes: a.SizeBytes, Source: a.Source, SharkfinAttachmentId: a.SharkfinAttachmentID, CreatedBy: a.CreatedBy,
		CreatedAt: timeToProto(a.CreatedAt), Url: u.Inline, DownloadUrl: u.Download, UrlExpiresAt: timeToProto(u.ExpiresAt),
	}
}
