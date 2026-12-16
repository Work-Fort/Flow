// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"fmt"
	"net/http"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PostNotice implements domain.ChatProvider. Sharkfin answers 201 for a new
// message and 200 for a repeated idempotency key: both mean delivered.
func (a *Adapter) PostNotice(ctx context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	// mentions is always sent: omitting it would make Sharkfin parse the body.
	body := map[string]any{"body": n.Content, "mentions": append([]string{}, n.Mentions...)}
	if n.IdempotencyKey != "" {
		body["idempotency_key"] = n.IdempotencyKey
	}
	if len(n.AttachmentIDs) > 0 {
		body["attachment_ids"] = n.AttachmentIDs
	}
	var out struct {
		ID         int64    `json:"id"`
		Unresolved []string `json:"unresolved_mentions"`
	}
	if err := a.client.do(ctx, http.MethodPost, messagesPath(n.Channel), body, &out); err != nil {
		return nil, fmt.Errorf("sharkfin post notice to %s: %w", n.Channel, err)
	}
	return &domain.ChatNoticeResult{MessageID: out.ID, UnresolvedMentions: out.Unresolved}, nil
}
