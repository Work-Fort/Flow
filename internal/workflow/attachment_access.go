// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// chatAttachmentID is what an attachment ID may look like. The ID becomes part
// of a path, and the one that is checked must be the one that is downloaded.
var chatAttachmentID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// errChatAttachmentDenied is the one answer for every attachment that a person
// may not read, does not exist or was removed: it must not tell which.
var errChatAttachmentDenied = fmt.Errorf("%w: you can't copy this Sharkfin attachment; upload the file instead", domain.ErrPermissionDenied)

// errChatAttachmentNoPerson refuses callers whom Sharkfin can't be asked about.
var errChatAttachmentNoPerson = fmt.Errorf("%w: only someone signed in with their own account can copy Sharkfin attachments; upload the file instead", domain.ErrPermissionDenied)

// checkChatAttachment returns nil only if the chat service says that p may read
// the attachment now. Flow's own access never counts. Errors:
//   - domain.ErrPermissionDenied when p may not, or is nobody
//   - domain.ErrAttachmentAccessUnknown when the chat service gave no answer
//   - domain.ErrInvalidState when the chat provider can't be asked
func (s *Service) checkChatAttachment(ctx context.Context, p domain.TokenPerson, id string) error {
	if p.Issuer == "" || p.Subject == "" {
		return errChatAttachmentNoPerson
	}
	access, ok := s.chat.(domain.ChatAttachmentAccess)
	if s.chat == nil || !ok {
		return fmt.Errorf("%w: no chat provider that can check access to attachments is configured", domain.ErrInvalidState)
	}
	if !chatAttachmentID.MatchString(id) {
		return errChatAttachmentDenied
	}
	allowed, err := access.CanReadAttachment(ctx, p, id)
	if err != nil {
		// The caller learns only that there was no answer.
		log.Warn("sharkfin attachment not copied: access can't be checked", "attachment", id, "err", err)
		return domain.ErrAttachmentAccessUnknown
	}
	if !allowed {
		return errChatAttachmentDenied
	}
	return nil
}

// downloadChatAttachment downloads an attachment for p, after checking that p
// may read it. Every copy of a chat attachment goes through here.
func (s *Service) downloadChatAttachment(ctx context.Context, p domain.TokenPerson, id string) (*domain.ChatAttachmentFile, error) {
	down, ok := s.chat.(domain.ChatAttachmentDownloader)
	if s.chat == nil || !ok {
		return nil, fmt.Errorf("%w: no chat provider that can read attachments is configured", domain.ErrInvalidState)
	}
	if err := s.checkChatAttachment(ctx, p, id); err != nil {
		return nil, err
	}
	f, err := down.DownloadAttachment(ctx, id)
	if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrPermissionDenied) {
		return nil, fmt.Errorf("%w: sharkfin attachment %s can't be read: %w", domain.ErrValidation, id, err)
	}
	return f, err
}
