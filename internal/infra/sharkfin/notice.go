// SPDX-License-Identifier: Apache-2.0
package sharkfin

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/types/known/structpb"

	"github.com/Work-Fort/Flow/internal/domain"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
)

// PostNotice implements domain.ChatProvider. Sharkfin answers 201 for a new
// message and 200 for a repeated idempotency key: both mean delivered.
func (a *Adapter) PostNotice(ctx context.Context, n domain.ChatNotice) (*domain.ChatNoticeResult, error) {
	// mentions is always sent: omitting it would make Sharkfin parse the body.
	body := &sharkfinv1.SendMessageRequest{
		Body: validText(n.Content), Mentions: &structpb.ListValue{}, AttachmentIds: n.AttachmentIDs,
	}
	for _, m := range n.Mentions {
		body.Mentions.Values = append(body.Mentions.Values, structpb.NewStringValue(validText(m)))
	}
	if n.IdempotencyKey != "" {
		body.IdempotencyKey = &n.IdempotencyKey
	}
	var out struct {
		ID         int64    `json:"id"`
		Unresolved []string `json:"unresolved_mentions"`
	}
	if err := a.post(ctx, messagesPath(n.Channel), body, &out); err != nil {
		return nil, fmt.Errorf("sharkfin post notice to %s: %w", n.Channel, err)
	}
	return &domain.ChatNoticeResult{MessageID: out.ID, UnresolvedMentions: out.Unresolved}, nil
}
