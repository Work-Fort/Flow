// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/feedlog"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// maxNexusWebhookBody bounds a Nexus event body.
const maxNexusWebhookBody = 1 << 20

// NexusWebhookConfig configures POST /v1/webhooks/nexus.
type NexusWebhookConfig struct {
	// Subscriptions are Flow's subscriptions in Nexus, one per node; none
	// leaves the receiver unconfigured.
	Subscriptions []NexusSubscription
	Store         domain.NexusStore
	Service       *workflow.Service
}

// NexusSubscription is one of Flow's webhook subscriptions in Nexus.
type NexusSubscription struct {
	// ID is the subscription's ID (wh_...).
	ID string
	// Verifier checks the Standard Webhooks signature with the
	// subscription's whsec_ secret.
	Verifier *stdwebhook.Verifier
}

// nexusSubscriptionIDs returns the IDs of subs.
func nexusSubscriptionIDs(subs []NexusSubscription) []string {
	ids := make([]string, 0, len(subs))
	for _, s := range subs {
		ids = append(ids, s.ID)
	}
	return ids
}

func writeNexusWebhookError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

// nexusWebhookIDPrefix is the start of every webhook-id of a subscription
// (msg_<id without wh_>_<seq>).
func nexusWebhookIDPrefix(subscriptionID string) string {
	return "msg_" + strings.TrimPrefix(subscriptionID, "wh_") + "_"
}

// findNexusSubscription returns the subscription a webhook-id belongs to: the
// one with the longest matching prefix, as an ID may itself hold a "_".
func findNexusSubscription(subs []NexusSubscription, webhookID string) (NexusSubscription, bool) {
	var found NexusSubscription
	ok := false
	for _, s := range subs {
		if strings.HasPrefix(webhookID, nexusWebhookIDPrefix(s.ID)) && (!ok || len(s.ID) > len(found.ID)) {
			found, ok = s, true
		}
	}
	return found, ok
}

// HandleNexusWebhook returns the handler of POST /v1/webhooks/nexus. It needs
// no Flow credentials: every delivery must carry a valid Standard Webhooks
// signature, made with the secret of the subscription its webhook-id names
// (422 when Flow is not configured with that one). It answers 2xx only once
// the event is stored, so Nexus sends an event again until Flow has it; a
// repeated webhook-id is answered 200 and dropped. It never answers 410, which
// would disable the subscription.
func HandleNexusWebhook(cfg NexusWebhookConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(cfg.Subscriptions) == 0 || cfg.Service == nil || cfg.Store == nil {
			writeNexusWebhookError(w, http.StatusServiceUnavailable,
				"nexus webhooks are not configured (set --nexus-jobs-url, --nexus-webhook-id and --nexus-webhook-secret-file)")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNexusWebhookBody))
		if err != nil {
			writeNexusWebhookError(w, http.StatusRequestEntityTooLarge, "body too large")
			return
		}
		// The webhook-id only selects the secret here; the signature covers it.
		sentID := strings.TrimSpace(r.Header.Get(stdwebhook.HeaderID))
		if sentID == "" {
			writeNexusWebhookError(w, http.StatusUnauthorized, stdwebhook.ErrMissingHeaders.Error())
			return
		}
		sub, ok := findNexusSubscription(cfg.Subscriptions, sentID)
		if !ok {
			log.Warn("nexus webhook refused: not of a configured subscription", "webhook_id", sentID)
			writeNexusWebhookError(w, http.StatusUnprocessableEntity,
				"webhook-id is not of a subscription Flow is configured with (--nexus-webhook-id)")
			return
		}
		id, err := sub.Verifier.Verify(r.Header, body)
		if err != nil {
			log.Warn("nexus webhook refused", "subscription", sub.ID, "err", err)
			writeNexusWebhookError(w, http.StatusUnauthorized, err.Error())
			return
		}
		ctx := r.Context()
		seen, err := cfg.Store.HasNexusWebhookEvent(ctx, sub.ID, id)
		if err != nil {
			log.Error("nexus webhook: read stored events", "err", err)
			writeNexusWebhookError(w, http.StatusInternalServerError, "event not stored")
			return
		}
		if seen {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"duplicate":true}`))
			return
		}
		if handled, ok := handleNexusHoldEvent(ctx, w, cfg.Service, body, id); handled {
			if ok {
				if err := cfg.Store.RecordNexusWebhookEvent(ctx, sub.ID, id, "vm.hold"); err != nil {
					log.Error("nexus webhook: event id not stored", "webhook_id", id, "err", err)
				}
				w.WriteHeader(http.StatusNoContent)
			}
			return
		}
		typ, data, known, err := decodeNexusJobEvent(body)
		if err != nil {
			feedlog.Unparsed(feedlog.NexusJobWebhook, typ, err, "webhook_id", id)
			writeNexusWebhookError(w, http.StatusBadRequest, "body is not a Nexus job event")
			return
		}
		if known {
			if err := cfg.Service.HandleNexusEvent(ctx, workflow.NexusEvent{WebhookID: id, Type: typ, Data: data}); err != nil {
				log.Error("nexus webhook: event not stored", "webhook_id", id, "type", typ, "err", err)
				status := http.StatusInternalServerError
				if errors.Is(err, domain.ErrRuntimeUnavailable) {
					status = http.StatusServiceUnavailable
				}
				writeNexusWebhookError(w, status, "event not stored")
				return
			}
		} else {
			log.Info("nexus webhook: event type ignored", "webhook_id", id, "type", typ)
		}
		if err := cfg.Store.RecordNexusWebhookEvent(ctx, sub.ID, id, typ); err != nil {
			log.Error("nexus webhook: event id not stored", "webhook_id", id, "err", err)
			writeNexusWebhookError(w, http.StatusInternalServerError, "event not stored")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
