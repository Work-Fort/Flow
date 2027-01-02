// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/Work-Fort/Proto/wire"
)

// Sharkfin's webhooks come in two shapes while Sharkfin moves to Proto
// (#workfort#1998): its own JSON ({"event": "message.new", ...}, numeric
// IDs) and Standard Webhooks bodies with workfort.sharkfin.v1 data
// ({"type": "message.posted", "data": {...}}, IDs as strings). Both are
// read into sharkfinWebhookPayload.

// sharkfinEventMessagePosted is the Proto type of a posted message; the
// Sharkfin JSON names it "message.new".
const (
	sharkfinEventMessageNew    = "message.new"
	sharkfinEventMessagePosted = "message.posted"
)

// flexID decodes a Sharkfin ID or seq sent as a JSON number or as a string
// of digits (ProtoJSON writes 64-bit integers as strings).
type flexID int64

func (f *flexID) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		if s == "" {
			*f = 0
			return nil
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return errors.New("id is not an integer")
	}
	*f = flexID(n)
	return nil
}

// sharkfinJSONPayload is Sharkfin's own webhook body. Field names match
// WebhookPayload and PromptRespondedWebhookPayload in Sharkfin's
// pkg/daemon/webhooks.go.
type sharkfinJSONPayload struct {
	Event       string  `json:"event"`
	ChannelName string  `json:"channel_name"`
	From        string  `json:"from"`
	MessageID   flexID  `json:"message_id"`
	Metadata    *string `json:"metadata"` // JSON string or null

	QuestionMessageID flexID   `json:"question_message_id"`
	ReplyMessageID    flexID   `json:"reply_message_id"`
	Responder         string   `json:"responder"`
	ResponderType     string   `json:"responder_type"`
	SelectedIDs       []string `json:"selected_ids"`
	OtherText         *string  `json:"other_text"`
	Source            string   `json:"source"`
	Note              string   `json:"note"`
	ResponseID        flexID   `json:"response_id"`
}

// sharkfinEnvelopePeek tells the two shapes apart.
type sharkfinEnvelopePeek struct {
	Event string          `json:"event"`
	Type  string          `json:"type"`
	Data  json.RawMessage `json:"data"`
}

// decodeSharkfinWebhook reads a Sharkfin webhook body of either shape. It
// returns the event type also when the body can't be read, for the log.
func decodeSharkfinWebhook(body []byte) (sharkfinWebhookPayload, string, error) {
	var peek sharkfinEnvelopePeek
	if err := json.Unmarshal(body, &peek); err != nil {
		return sharkfinWebhookPayload{}, "", err
	}
	if peek.Event == "" && peek.Type != "" && len(peek.Data) > 0 {
		p, err := decodeSharkfinStandardWebhook(body, peek.Type)
		return p, peek.Type, err
	}
	var raw sharkfinJSONPayload
	if err := json.Unmarshal(body, &raw); err != nil {
		return sharkfinWebhookPayload{}, peek.Event, err
	}
	p := sharkfinWebhookPayload{
		Event:             raw.Event,
		ChannelName:       raw.ChannelName,
		From:              raw.From,
		MessageID:         int64(raw.MessageID),
		Metadata:          raw.Metadata,
		QuestionMessageID: int64(raw.QuestionMessageID),
		ReplyMessageID:    int64(raw.ReplyMessageID),
		Responder:         raw.Responder,
		ResponderType:     raw.ResponderType,
		SelectedIDs:       raw.SelectedIDs,
		Source:            raw.Source,
		Note:              raw.Note,
		ResponseID:        int64(raw.ResponseID),
	}
	if raw.OtherText != nil {
		p.OtherText = *raw.OtherText
	}
	return p, raw.Event, nil
}

// decodeSharkfinStandardWebhook reads a Standard Webhooks body with
// workfort.sharkfin.v1 data. Event types Flow doesn't read are returned
// with only the event set.
func decodeSharkfinStandardWebhook(body []byte, eventType string) (sharkfinWebhookPayload, error) {
	switch eventType {
	case sharkfinEventA2UIResponded:
		var m sharkfinv1.A2UIResponded
		if _, _, err := wire.UnmarshalStandardWebhook(body, &m); err != nil {
			return sharkfinWebhookPayload{}, err
		}
		question, err := parseSharkfinID("message_id", m.GetMessageId())
		if err != nil {
			return sharkfinWebhookPayload{}, err
		}
		reply, err := parseSharkfinID("reply_message_id", m.GetReplyMessageId())
		if err != nil {
			return sharkfinWebhookPayload{}, err
		}
		return sharkfinWebhookPayload{
			Event:             sharkfinEventA2UIResponded,
			ChannelName:       m.GetChannel(),
			QuestionMessageID: question,
			ReplyMessageID:    reply,
			Responder:         m.GetResponder().GetUsername(),
			ResponderType:     m.GetResponder().GetKind(),
			SelectedIDs:       m.GetChoices(),
			OtherText:         m.GetOtherText(),
			Source:            m.GetSource(),
			Note:              m.GetNote(),
			ResponseID:        m.GetResponseId(),
		}, nil
	case sharkfinEventMessagePosted:
		var m sharkfinv1.MessagePosted
		if _, _, err := wire.UnmarshalStandardWebhook(body, &m); err != nil {
			return sharkfinWebhookPayload{}, err
		}
		id, err := parseSharkfinID("message_id", m.GetMessageId())
		if err != nil {
			return sharkfinWebhookPayload{}, err
		}
		p := sharkfinWebhookPayload{
			Event:       sharkfinEventMessageNew,
			ChannelName: m.GetChannel(),
			From:        m.GetSender().GetUsername(),
			MessageID:   id,
		}
		if md := m.GetMetadata(); md != nil {
			raw, err := wire.Marshal(md)
			if err != nil {
				return sharkfinWebhookPayload{}, fmt.Errorf("metadata: %w", err)
			}
			s := string(raw)
			p.Metadata = &s
		}
		return p, nil
	default:
		return sharkfinWebhookPayload{Event: eventType}, nil
	}
}

// parseSharkfinID reads an opaque Proto ID that Flow keeps as a number (a
// Sharkfin message ID). "" is 0.
func parseSharkfinID(field, s string) (int64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s is not a Sharkfin message number", field)
	}
	return n, nil
}

// errSharkfinNoMetadata marks an empty metadata string (nothing to read).
var errSharkfinNoMetadata = errors.New("no metadata")

// decodeSharkfinCommand reads a Flow command from message metadata. It
// returns (nil, nil) when the metadata carries no Flow command.
func decodeSharkfinCommand(metadata *string) (*sharkfinCommandPayload, error) {
	if metadata == nil || len(bytes.TrimSpace([]byte(*metadata))) == 0 || *metadata == "null" {
		return nil, errSharkfinNoMetadata
	}
	var meta sharkfinMessageMeta
	if err := json.Unmarshal([]byte(*metadata), &meta); err != nil {
		return nil, fmt.Errorf("metadata: %w", err)
	}
	if meta.EventType != "flow_command" {
		return nil, nil
	}
	var cmd sharkfinCommandPayload
	if err := json.Unmarshal(meta.EventPayload, &cmd); err != nil {
		return nil, fmt.Errorf("flow_command payload: %w", err)
	}
	return &cmd, nil
}
