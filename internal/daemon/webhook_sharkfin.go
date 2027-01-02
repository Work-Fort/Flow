// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/feedlog"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// sharkfinWebhookPayload is a Sharkfin webhook as Flow reads it, from
// either of Sharkfin's shapes (see decodeSharkfinWebhook).
type sharkfinWebhookPayload struct {
	Event       string
	ChannelName string
	From        string
	MessageID   int64
	Metadata    *string // JSON object as a string, or nil

	// a2ui.responded: an answer to a question card Flow posted.
	QuestionMessageID int64
	ReplyMessageID    int64
	Responder         string
	ResponderType     string
	SelectedIDs       []string
	OtherText         string
	// Note goes with the selected option. ResponseID is Sharkfin's ID of the
	// answer.
	Note       string
	ResponseID int64
	// Source names who resolved a card without answering it ("flow" when
	// Flow closed it itself).
	Source string
}

// sharkfinEventA2UIResponded is the event of an answer to a question card.
const sharkfinEventA2UIResponded = "a2ui.responded"

// GateCardAnswerer applies answers to gate cards (workflow.Service).
type GateCardAnswerer interface {
	AnswerGateCard(ctx context.Context, ans workflow.GateCardAnswer) (string, error)
}

// SharkfinWebhookConfig configures the Sharkfin webhook receiver.
type SharkfinWebhookConfig struct {
	// Commands receives Flow commands in message metadata; nil parses
	// them only.
	Commands CommandHandler
	// GateCards receives a2ui.responded answers; nil ignores them.
	GateCards GateCardAnswerer
}

// gateCardAnswerTimeout bounds applying one answer, which may run the
// gate's hooks.
const gateCardAnswerTimeout = 2 * time.Minute

// sharkfinMessageMeta is the sidecar metadata on messages sent with a Flow command.
type sharkfinMessageMeta struct {
	EventType    string          `json:"event_type"`
	EventPayload json.RawMessage `json:"event_payload"`
}

// sharkfinCommandPayload is the event_payload when event_type == "flow_command".
type sharkfinCommandPayload struct {
	Action     string `json:"action"`
	WorkItemID string `json:"work_item_id,omitempty"`
}

// FlowCommand is a parsed, dispatched command received from Sharkfin.
// Exported so that tests in package daemon_test can reference it.
type FlowCommand struct {
	Action     string
	WorkItemID string
	FromAgent  string
	Channel    string
	MessageID  int64
}

// CommandHandler is called when a valid Flow command is parsed from a webhook.
type CommandHandler func(cmd *FlowCommand)

// HandleSharkfinWebhook returns an http.Handler for POST /v1/webhooks/sharkfin.
// If handler is nil, commands are parsed but not dispatched (useful for testing
// parse-only behaviour). Always responds 204 No Content — Sharkfin does not
// use the response body.
func HandleSharkfinWebhook(handler CommandHandler) http.Handler {
	return HandleSharkfinWebhookWith(SharkfinWebhookConfig{Commands: handler})
}

// HandleSharkfinWebhookWith returns the POST /v1/webhooks/sharkfin handler:
// a2ui.responded answers go to cfg.GateCards, Flow commands in message
// metadata to cfg.Commands. It answers 204 No Content, also for events it
// ignores or refuses, except 500 when an answer could not be processed (so
// Sharkfin may deliver it again).
func HandleSharkfinWebhookWith(cfg SharkfinWebhookConfig) http.Handler {
	handler := cfg.Commands
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			feedlog.Unparsed(feedlog.SharkfinWebhook, "", err)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		payload, event, err := decodeSharkfinWebhook(body)
		if err != nil {
			feedlog.Unparsed(feedlog.SharkfinWebhook, event, err)
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if payload.Event == sharkfinEventA2UIResponded {
			// Flow's own resolutions (a gate decided in Flow) echo back:
			// they are not answers.
			if strings.EqualFold(strings.TrimSpace(payload.Source), workflow.GateCardSourceFlow) {
				log.Debug("sharkfin answer ignored: resolved by flow", "question", payload.QuestionMessageID)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if cfg.GateCards == nil || payload.QuestionMessageID == 0 {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			// Finish applying the answer even if Sharkfin hangs up.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), gateCardAnswerTimeout)
			defer cancel()
			outcome, err := cfg.GateCards.AnswerGateCard(ctx, workflow.GateCardAnswer{
				QuestionMessageID: payload.QuestionMessageID,
				ReplyMessageID:    payload.ReplyMessageID,
				Responder:         payload.Responder,
				ResponderType:     payload.ResponderType,
				SelectedIDs:       payload.SelectedIDs,
				OtherText:         payload.OtherText,
				Note:              payload.Note,
				ResponseID:        payload.ResponseID,
			})
			if err != nil {
				log.Error("sharkfin answer not processed", "question", payload.QuestionMessageID, "reply", payload.ReplyMessageID, "err", err)
				http.Error(w, "answer not processed", http.StatusInternalServerError)
				return
			}
			log.Debug("sharkfin answer", "question", payload.QuestionMessageID, "reply", payload.ReplyMessageID, "outcome", outcome)
			w.WriteHeader(http.StatusNoContent)
			return
		}

		if payload.Event != sharkfinEventMessageNew && payload.Event != "" {
			log.Debug("sharkfin webhook: event type ignored", "event", payload.Event)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// Only act on messages that carry a Flow command in metadata.
		cmdPayload, err := decodeSharkfinCommand(payload.Metadata)
		switch {
		case errors.Is(err, errSharkfinNoMetadata):
		case err != nil:
			feedlog.Unparsed(feedlog.SharkfinWebhook, payload.Event, err, "message", payload.MessageID)
		case cmdPayload != nil && handler != nil:
			handler(&FlowCommand{
				Action:     cmdPayload.Action,
				WorkItemID: cmdPayload.WorkItemID,
				FromAgent:  payload.From,
				Channel:    payload.ChannelName,
				MessageID:  payload.MessageID,
			})
		}

		w.WriteHeader(http.StatusNoContent)
	})
}
