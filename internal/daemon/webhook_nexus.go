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
	// Verifier checks the Standard Webhooks signature with the
	// subscription's whsec_ secret; nil leaves the receiver unconfigured.
	Verifier *stdwebhook.Verifier
	// SubscriptionID is Flow's subscription in Nexus (wh_...).
	SubscriptionID string
	Store          domain.NexusStore
	Service        *workflow.Service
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

// HandleNexusWebhook returns the handler of POST /v1/webhooks/nexus. It needs
// no Flow credentials: every delivery must carry a valid Standard Webhooks
// signature. It answers 2xx only once the event is stored, so Nexus sends an
// event again until Flow has it; a repeated webhook-id is answered 200 and
// dropped. It never answers 410, which would disable the subscription.
func HandleNexusWebhook(cfg NexusWebhookConfig) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.Verifier == nil || cfg.SubscriptionID == "" || cfg.Service == nil || cfg.Store == nil {
			writeNexusWebhookError(w, http.StatusServiceUnavailable,
				"nexus webhooks are not configured (set --nexus-jobs-url, --nexus-webhook-id and --nexus-webhook-secret-file)")
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxNexusWebhookBody))
		if err != nil {
			writeNexusWebhookError(w, http.StatusRequestEntityTooLarge, "body too large")
			return
		}
		id, err := cfg.Verifier.Verify(r.Header, body)
		if err != nil {
			log.Warn("nexus webhook refused", "err", err)
			writeNexusWebhookError(w, http.StatusUnauthorized, err.Error())
			return
		}
		if !strings.HasPrefix(id, nexusWebhookIDPrefix(cfg.SubscriptionID)) {
			writeNexusWebhookError(w, http.StatusUnprocessableEntity,
				"webhook-id is not of the subscription Flow is configured with ("+cfg.SubscriptionID+")")
			return
		}
		ctx := r.Context()
		seen, err := cfg.Store.HasNexusWebhookEvent(ctx, cfg.SubscriptionID, id)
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
				if err := cfg.Store.RecordNexusWebhookEvent(ctx, cfg.SubscriptionID, id, "vm.hold"); err != nil {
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
		if err := cfg.Store.RecordNexusWebhookEvent(ctx, cfg.SubscriptionID, id, typ); err != nil {
			log.Error("nexus webhook: event id not stored", "webhook_id", id, "err", err)
			writeNexusWebhookError(w, http.StatusInternalServerError, "event not stored")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
