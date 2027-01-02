// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"net/http"
	"net/url"
	"time"
)

// Gate card decisions and states.
const (
	GateCardApprove = "approve"
	GateCardReject  = "reject"

	GateCardOpen       = "open"
	GateCardResolved   = "resolved"
	GateCardSuperseded = "superseded"

	// GateCardLatestVideo, in GateCardInput.ItemAttachmentIDs or
	// GateCardOption.AttachmentID, is the newest video attached to the item.
	GateCardLatestVideo = "latest_video"
)

// GateCardOption is one choice of a gate card.
type GateCardOption struct {
	// ID defaults to the option's letter (A, B, ...).
	ID    string `json:"id,omitempty"`
	Label string `json:"label"`
	// Action is GateCardApprove or GateCardReject.
	Action string `json:"action"`
	// TransitionID (ID or key) is the approval transition out of the gate.
	TransitionID string `json:"transition_id,omitempty"`
	// AttachmentID, shown with the option, is an attachment of the work item
	// itself, GateCardLatestVideo or a Sharkfin attachment.
	AttachmentID string `json:"attachment_id,omitempty"`
}

// GateCardInput is the body of [APIClient.CreateGateCard]. All fields are
// optional: by default Flow posts Approve and Send back, or with AllowOther
// Approve and a free-text answer that rejects, to the instance's notify channel.
type GateCardInput struct {
	Channel     string           `json:"channel,omitempty"`
	Question    string           `json:"question,omitempty"`
	Options     []GateCardOption `json:"options,omitempty"`
	AllowOther  *bool            `json:"allow_other,omitempty"`
	OtherAction string           `json:"other_action,omitempty"`
	For         []string         `json:"for,omitempty"`
	// ReplyTo are the chat handles that the answers mention; by default the
	// caller.
	ReplyTo []string `json:"reply_to,omitempty"`
	// AttachmentIDs are Sharkfin attachments. The first video among them and
	// ItemAttachmentIDs, or else the first picture, is shown inside the card.
	AttachmentIDs []string `json:"attachment_ids,omitempty"`
	// ItemAttachmentIDs are attachments of the work item itself, or
	// GateCardLatestVideo.
	ItemAttachmentIDs []string `json:"item_attachment_ids,omitempty"`
}

// GateCard is a Sharkfin question card whose answer approves or rejects a
// work item at a gate step.
type GateCard struct {
	ID                     string           `json:"id"`
	WorkItemID             string           `json:"work_item_id"`
	InstanceID             string           `json:"instance_id"`
	StepID                 string           `json:"step_id"`
	Channel                string           `json:"channel"`
	QuestionMessageID      int64            `json:"question_message_id"`
	QuestionSeq            int64            `json:"question_seq"`
	Question               string           `json:"question"`
	Options                []GateCardOption `json:"options"`
	AllowOther             bool             `json:"allow_other"`
	OtherAction            string           `json:"other_action,omitempty"`
	AllowedResponders      []string         `json:"allowed_responders,omitempty"`
	Status                 string           `json:"status"`
	ResolvedReplyMessageID int64            `json:"resolved_reply_message_id,omitempty"`
	ResolvedBy             string           `json:"resolved_by,omitempty"`
	ResolvedAt             *time.Time       `json:"resolved_at,omitempty"`
	CreatedAt              time.Time        `json:"created_at"`
}

// CreateGateCard posts a gate card for a work item at its gate step,
// superseding its earlier open cards at that step.
func (c *APIClient) CreateGateCard(ctx context.Context, itemID string, in GateCardInput) (*GateCard, error) {
	var out GateCard
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/items/"+url.PathEscape(itemID)+"/gate-card", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListGateCards returns a work item's gate cards, newest first.
func (c *APIClient) ListGateCards(ctx context.Context, itemID string) ([]GateCard, error) {
	var out []GateCard
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/items/"+url.PathEscape(itemID)+"/gate-cards", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
