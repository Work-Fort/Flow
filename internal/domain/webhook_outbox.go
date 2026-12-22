// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"strings"
	"time"
)

// WebhookSubscriber is a service Flow sends Standard Webhooks to. Subscribers
// are runtime-wide, from Flow's config.
type WebhookSubscriber struct {
	ID  string
	URL string
	// Secret is the whsec_ signing secret, read from the subscriber's secret
	// file. It is never stored or logged.
	Secret string
	// Events are the event types sent: exact ("hold.released"), a prefix
	// ("hold.*") or everything ("*").
	Events []string
	// Principal is who the subscriber belongs to. When a policy is active, it
	// only gets events of targets the principal may read.
	Principal string
}

// Wants reports whether s subscribed to eventType.
func (s WebhookSubscriber) Wants(eventType string) bool {
	for _, f := range s.Events {
		f = strings.TrimSpace(f)
		switch {
		case f == "*" || f == eventType:
			return true
		case strings.HasSuffix(f, ".*") && strings.HasPrefix(eventType, strings.TrimSuffix(f, "*")):
			return true
		}
	}
	return false
}

// Webhook outbox message statuses.
const (
	WebhookPending   = "pending"
	WebhookDelivered = "delivered"
	WebhookFailed    = "failed" // given up
)

// WebhookMessage is one event to send to one subscriber. Its WebhookID stays
// the same on every attempt.
type WebhookMessage struct {
	Seq          int64
	WebhookID    string
	SubscriberID string
	// OrderKey orders a subscriber's messages: one with the same key is
	// sent only once every earlier one was delivered or given up.
	OrderKey      string
	EventType     string
	Body          []byte
	Status        string
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
}

// WebhookOutboxStore is the durable outbox of outgoing webhooks.
type WebhookOutboxStore interface {
	// EnqueueWebhooks stores pending messages and sets their Seq.
	EnqueueWebhooks(ctx context.Context, msgs []*WebhookMessage) error
	// DueWebhooks lists pending messages due at now whose subscriber has no
	// earlier pending message with the same order key, oldest first.
	DueWebhooks(ctx context.Context, now time.Time, limit int) ([]*WebhookMessage, error)
	// FinishWebhook marks a message delivered or failed.
	FinishWebhook(ctx context.Context, seq int64, status, lastError string, attempts int) error
	// RetryWebhook records a failed attempt and when to try again.
	RetryWebhook(ctx context.Context, seq int64, attempts int, next time.Time, lastError string) error
	// PruneWebhooks deletes delivered and failed messages created before
	// before and returns how many it deleted. Pending messages are never
	// deleted.
	PruneWebhooks(ctx context.Context, before time.Time) (int64, error)
}

// AuditEventWebhookFailed records an outgoing webhook Flow gave up on. It
// carries no body.
const AuditEventWebhookFailed AuditEventType = "webhook_delivery_failed"
