// SPDX-License-Identifier: Apache-2.0

// Package notifications keeps Flow's notification stream: the rows of
// GET /v1/notifications/subscribe (workfort.common.v1.Notification and
// NotificationDismissed frames), written as work items change, and an
// in-process hub fanning new rows out to connected subscribers.
package notifications

import (
	"sync"

	"github.com/Work-Fort/Flow/internal/domain"
)

// subscriptionBuffer is how many rows a subscriber may lag behind before it
// is dropped (it reconnects with since and replays them).
const subscriptionBuffer = 256

// KindRefresh marks a row that only tells streams to count the badge again. It
// is never stored. RecipientPrincipal is the user whose preferences changed, or
// empty when an item's due time did, which matters to users with a due window.
const KindRefresh = "refresh"

// KindProvisioning marks progress of a run that sets up a project. It is never
// stored.
const KindProvisioning = "project_provisioning"

// KindCeremony marks a hardware-key ceremony that is new or changed its state. It
// is never stored.
const KindCeremony = "ceremony_status"

// Hub fans new notification rows out to subscribers. It is safe for
// concurrent use; the zero value is not: use NewHub.
type Hub struct {
	mu        sync.Mutex
	subs      map[*Subscription]struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// NewHub returns an empty hub.
func NewHub() *Hub {
	return &Hub{subs: map[*Subscription]struct{}{}, done: make(chan struct{})}
}

// Subscription receives the rows published after it was made.
type Subscription struct {
	hub    *Hub
	events chan *domain.Notification
	lost   chan struct{}
	once   sync.Once
}

// Subscribe returns a new subscription. Close it when done.
func (h *Hub) Subscribe() *Subscription {
	s := &Subscription{hub: h, events: make(chan *domain.Notification, subscriptionBuffer), lost: make(chan struct{})}
	h.mu.Lock()
	defer h.mu.Unlock()
	select {
	case <-h.done:
		s.drop()
	default:
		h.subs[s] = struct{}{}
	}
	return s
}

// Events delivers the published rows, in publishing order. Rows must not be
// modified.
func (s *Subscription) Events() <-chan *domain.Notification { return s.events }

// Lost is closed when the subscription fell too far behind (or the hub
// closed) and no longer receives rows.
func (s *Subscription) Lost() <-chan struct{} { return s.lost }

// Close ends the subscription.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	delete(s.hub.subs, s)
	s.hub.mu.Unlock()
}

func (s *Subscription) drop() {
	s.once.Do(func() { close(s.lost) })
}

// Publish hands n to every subscriber without blocking. A subscriber whose
// buffer is full is dropped.
func (h *Hub) Publish(n *domain.Notification) {
	if h == nil || n == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		select {
		case s.events <- n:
		default:
			delete(h.subs, s)
			s.drop()
		}
	}
}

// Done is closed when the hub closes.
func (h *Hub) Done() <-chan struct{} { return h.done }

// Close drops every subscriber and refuses new ones (server shutdown).
func (h *Hub) Close() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		close(h.done)
		for s := range h.subs {
			delete(h.subs, s)
			s.drop()
		}
	})
}
