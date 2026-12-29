// SPDX-License-Identifier: Apache-2.0

// Package webhookout sends Flow's outgoing Standard Webhooks from the durable
// outbox: signed with each subscriber's whsec_ secret, with the same
// webhook-id on every attempt, in order per order key, retried with backoff
// until MaxAge, after which the message is given up and audited (without its
// body).
package webhookout

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

// Defaults.
const (
	DefaultMaxAge      = 24 * time.Hour
	DefaultRetryBase   = 5 * time.Second
	DefaultRetryMax    = 10 * time.Minute
	DefaultPoll        = 5 * time.Second
	DefaultRetention   = 7 * 24 * time.Hour
	DefaultPruneEvery  = time.Hour
	defaultHTTPTimeout = 15 * time.Second
	batchSize          = 50
)

// Auditor records audit events.
type Auditor interface {
	RecordAuditEvent(ctx context.Context, e *domain.AuditEvent) error
}

// firstPruneDelay is how long after the start the outbox is first pruned, unless
// PruneEvery is shorter.
const firstPruneDelay = 3 * time.Minute

// Config configures a Sender.
type Config struct {
	Store       domain.WebhookOutboxStore
	Audit       Auditor // may be nil
	Subscribers []domain.WebhookSubscriber
	Client      *http.Client
	RetryBase   time.Duration // first backoff; doubles per attempt
	RetryMax    time.Duration // longest backoff
	MaxAge      time.Duration // give up this long after the event
	Poll        time.Duration // how often due retries are looked for
	Retention   time.Duration // delivered and failed messages are deleted this long after the event
	PruneEvery  time.Duration // how often old messages are deleted
	Now         func() time.Time
}

type subscriber struct {
	domain.WebhookSubscriber
	signer *stdwebhook.Verifier
}

// Sender delivers the outbox.
type Sender struct {
	cfg  Config
	subs map[string]subscriber
	wake chan struct{}
	mu   sync.Mutex // serializes Enqueue so a hold's events keep their order
}

// New checks the subscribers and returns a Sender.
func New(cfg Config) (*Sender, error) {
	if cfg.Client == nil {
		cfg.Client = &http.Client{Timeout: defaultHTTPTimeout}
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = DefaultRetryBase
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = DefaultRetryMax
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	if cfg.Poll <= 0 {
		cfg.Poll = DefaultPoll
	}
	if cfg.Retention <= 0 {
		cfg.Retention = DefaultRetention
	}
	if cfg.PruneEvery <= 0 {
		cfg.PruneEvery = DefaultPruneEvery
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Sender{cfg: cfg, subs: map[string]subscriber{}, wake: make(chan struct{}, 1)}
	for _, sub := range cfg.Subscribers {
		if sub.ID == "" || sub.URL == "" {
			return nil, fmt.Errorf("webhook subscriber needs an id and a url")
		}
		if _, dup := s.subs[sub.ID]; dup {
			return nil, fmt.Errorf("webhook subscriber %q is listed twice", sub.ID)
		}
		if len(sub.Events) == 0 {
			return nil, fmt.Errorf("webhook subscriber %q has no events", sub.ID)
		}
		signer, err := stdwebhook.NewVerifier(sub.Secret)
		if err != nil {
			return nil, fmt.Errorf("webhook subscriber %q: %w", sub.ID, err)
		}
		s.subs[sub.ID] = subscriber{WebhookSubscriber: sub, signer: signer}
	}
	return s, nil
}

// Subscribers returns the configured subscribers.
func (s *Sender) Subscribers() []domain.WebhookSubscriber {
	out := make([]domain.WebhookSubscriber, 0, len(s.cfg.Subscribers))
	out = append(out, s.cfg.Subscribers...)
	return out
}

// NewWebhookID returns a new Standard Webhooks message ID.
func NewWebhookID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "msg_" + hex.EncodeToString(b)
}

// Event is one event for the subscribers that want it.
type Event struct {
	Type     string
	OrderKey string
	Body     []byte
	// Allowed, when set, decides per subscriber whether it may get the event.
	Allowed func(domain.WebhookSubscriber) bool
}

// Enqueue stores ev for every subscriber that wants it and wakes the sender.
func (s *Sender) Enqueue(ctx context.Context, ev Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	var msgs []*domain.WebhookMessage
	for _, sub := range s.cfg.Subscribers {
		if !sub.Wants(ev.Type) || (ev.Allowed != nil && !ev.Allowed(sub)) {
			continue
		}
		msgs = append(msgs, &domain.WebhookMessage{
			WebhookID: NewWebhookID(), SubscriberID: sub.ID, OrderKey: ev.OrderKey, EventType: ev.Type,
			Body: ev.Body, NextAttemptAt: now, CreatedAt: now,
		})
	}
	if len(msgs) == 0 {
		return nil
	}
	if err := s.cfg.Store.EnqueueWebhooks(ctx, msgs); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// Wake makes Run look for due messages now.
func (s *Sender) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Run sends due messages and prunes old ones until ctx ends.
func (s *Sender) Run(ctx context.Context) {
	t := time.NewTicker(s.cfg.Poll)
	defer t.Stop()
	// The first one waits less, but not nothing: many loops write while the
	// daemon starts.
	p := time.NewTimer(min(s.cfg.PruneEvery, firstPruneDelay))
	defer p.Stop()
	for {
		s.drain(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		case <-p.C:
			s.Prune(ctx)
			p.Reset(s.cfg.PruneEvery)
		}
	}
}

// Prune deletes delivered and failed messages older than Retention. Pending
// messages stay.
func (s *Sender) Prune(ctx context.Context) {
	n, err := s.cfg.Store.PruneWebhooks(ctx, s.cfg.Now().Add(-s.cfg.Retention))
	if err != nil {
		log.Warn("webhooks: prune the outbox", "err", err)
		return
	}
	if n > 0 {
		log.Info("webhooks: pruned the outbox", "deleted", n)
	}
}

// drain sends due messages until none is due. Messages of different order
// keys go out in parallel; one key's are sent one after the other.
func (s *Sender) drain(ctx context.Context) {
	for ctx.Err() == nil {
		due, err := s.cfg.Store.DueWebhooks(ctx, s.cfg.Now(), batchSize)
		if err != nil {
			log.Warn("webhooks: read the outbox", "err", err)
			return
		}
		if len(due) == 0 {
			return
		}
		var wg sync.WaitGroup
		delivered := false
		var dmu sync.Mutex
		for _, m := range due {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if s.send(ctx, m) {
					dmu.Lock()
					delivered = true
					dmu.Unlock()
				}
			}()
		}
		wg.Wait()
		if !delivered {
			return // everything due failed; wait for the backoff
		}
	}
}

// send makes one attempt and reports whether the message is done (delivered
// or given up), so the next one of its key may go.
func (s *Sender) send(ctx context.Context, m *domain.WebhookMessage) bool {
	sub, ok := s.subs[m.SubscriberID]
	attempts := m.Attempts + 1
	if !ok {
		s.giveUp(ctx, m, attempts, "subscriber is no longer configured")
		return true
	}
	errMsg := s.post(ctx, sub, m)
	if errMsg == "" {
		if err := s.cfg.Store.FinishWebhook(ctx, m.Seq, domain.WebhookDelivered, "", attempts); err != nil {
			log.Warn("webhooks: mark delivered", "webhook_id", m.WebhookID, "err", err)
		}
		return true
	}
	now := s.cfg.Now()
	if now.Sub(m.CreatedAt) >= s.cfg.MaxAge {
		s.giveUp(ctx, m, attempts, errMsg)
		return true
	}
	log.Warn("webhooks: delivery failed, will retry", "subscriber", m.SubscriberID, "webhook_id", m.WebhookID,
		"type", m.EventType, "attempt", attempts, "err", errMsg)
	if err := s.cfg.Store.RetryWebhook(ctx, m.Seq, attempts, now.Add(s.backoff(attempts)), errMsg); err != nil {
		log.Warn("webhooks: record retry", "webhook_id", m.WebhookID, "err", err)
	}
	return false
}

func (s *Sender) backoff(attempts int) time.Duration {
	d := s.cfg.RetryBase
	for i := 1; i < attempts && d < s.cfg.RetryMax; i++ {
		d *= 2
	}
	return min(d, s.cfg.RetryMax)
}

// post sends m once and returns why it failed, or "".
func (s *Sender) post(ctx context.Context, sub subscriber, m *domain.WebhookMessage) string {
	ts := s.cfg.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(m.Body))
	if err != nil {
		return "build request: " + err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(stdwebhook.HeaderID, m.WebhookID)
	req.Header.Set(stdwebhook.HeaderTimestamp, strconv.FormatInt(ts.Unix(), 10))
	req.Header.Set(stdwebhook.HeaderSignature, sub.signer.Sign(m.WebhookID, ts, m.Body))
	resp, err := s.cfg.Client.Do(req)
	if err != nil {
		return "send: " + err.Error()
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "status " + strconv.Itoa(resp.StatusCode)
	}
	return ""
}

func (s *Sender) giveUp(ctx context.Context, m *domain.WebhookMessage, attempts int, reason string) {
	log.Error("webhooks: gave up", "subscriber", m.SubscriberID, "webhook_id", m.WebhookID, "type", m.EventType,
		"attempts", attempts, "err", reason)
	if err := s.cfg.Store.FinishWebhook(ctx, m.Seq, domain.WebhookFailed, reason, attempts); err != nil {
		log.Warn("webhooks: mark failed", "webhook_id", m.WebhookID, "err", err)
	}
	if s.cfg.Audit == nil {
		return
	}
	payload, _ := json.Marshal(map[string]any{
		"subscriber_id": m.SubscriberID, "webhook_id": m.WebhookID, "event_type": m.EventType,
		"attempts": attempts, "error": reason, "first_attempt_at": m.CreatedAt,
	})
	if err := s.cfg.Audit.RecordAuditEvent(ctx, &domain.AuditEvent{
		Type: domain.AuditEventWebhookFailed, AgentName: m.SubscriberID, Payload: payload,
	}); err != nil {
		log.Warn("webhooks: audit a given-up webhook", "webhook_id", m.WebhookID, "err", err)
	}
}
