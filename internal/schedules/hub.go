// SPDX-License-Identifier: Apache-2.0
package schedules

import "sync"

// Hub tells the open wake streams of an agent that it has a new wake. The
// streams read the wakes from the store, so a missed signal costs at most a
// delay until the stream's next poll.
type Hub struct {
	mu     sync.Mutex
	subs   map[string]map[chan struct{}]struct{}
	done   chan struct{}
	closed bool
}

// NewHub returns an empty hub.
func NewHub() *Hub {
	return &Hub{subs: map[string]map[chan struct{}]struct{}{}, done: make(chan struct{})}
}

// Subscribe returns a channel that receives a signal when agentID has a new
// wake, and the function that ends the subscription.
func (h *Hub) Subscribe(agentID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[agentID] == nil {
		h.subs[agentID] = map[chan struct{}]struct{}{}
	}
	h.subs[agentID][ch] = struct{}{}
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.subs[agentID], ch)
		if len(h.subs[agentID]) == 0 {
			delete(h.subs, agentID)
		}
	}
}

// Notify signals the subscribers of agentID.
func (h *Hub) Notify(agentID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[agentID] {
		select {
		case ch <- struct{}{}:
		default: // a signal is pending already
		}
	}
}

// Subscribers counts the open subscriptions of agentID.
func (h *Hub) Subscribers(agentID string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[agentID])
}

// Done is closed by Close, when the server shuts down, so that the streams end.
func (h *Hub) Done() <-chan struct{} { return h.done }

// Close ends every stream. It may be called more than once.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.closed {
		h.closed = true
		close(h.done)
	}
}
