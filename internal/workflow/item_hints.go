// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"sync"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// itemHintBuffer is how many hints wait for one subscriber.
const itemHintBuffer = 64

// Hints about an item's discussion and files. Unlike the other hints they are
// not rule triggers.
const (
	HintCommentCreated    = "comment.created"
	HintCommentUpdated    = "comment.updated"
	HintCommentDeleted    = "comment.deleted"
	HintAttachmentCreated = "attachment.created"
	HintAttachmentDeleted = "attachment.deleted"
)

// ItemHint says that something happened to a work item. It carries no state:
// readers get that from the item.
type ItemHint struct {
	InstanceID string
	WorkItemID string
	// Event is domain.TriggerGateApproved, TriggerGateRejected or
	// TriggerItemEnteredStep, or one of the Hint constants.
	Event string
}

// ItemHints passes hints on to the subscribers in this process. It keeps
// nothing: a subscriber reads the items it follows after it subscribed. The
// zero value is ready to use.
type ItemHints struct {
	mu     sync.Mutex
	subs   map[*ItemHintSub]struct{}
	closed bool
}

// ItemHintSub is one subscription to the hints of an instance.
type ItemHintSub struct {
	hub        *ItemHints
	instanceID string
	events     chan ItemHint
	ended      bool
}

// ItemHints returns the hints about the service's work items.
func (s *Service) ItemHints() *ItemHints { return &s.hints }

// Subscribe follows the hints of one instance until Close.
func (h *ItemHints) Subscribe(instanceID string) *ItemHintSub {
	sub := &ItemHintSub{hub: h, instanceID: instanceID, events: make(chan ItemHint, itemHintBuffer)}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		sub.end()
		return sub
	}
	if h.subs == nil {
		h.subs = map[*ItemHintSub]struct{}{}
	}
	h.subs[sub] = struct{}{}
	return sub
}

// Events yields the hints. It is closed when the subscription ends: by Close,
// when the server shuts down, or when the subscriber fell behind. Hints are
// never left out silently, so a subscriber whose channel closes subscribes
// again and reads the items.
func (s *ItemHintSub) Events() <-chan ItemHint { return s.events }

// Close ends the subscription. It may be called more than once.
func (s *ItemHintSub) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.end()
}

// end runs under the hub's lock.
func (s *ItemHintSub) end() {
	if !s.ended {
		s.ended = true
		delete(s.hub.subs, s)
		close(s.events)
	}
}

// Close ends every subscription and refuses new ones.
func (h *ItemHints) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for sub := range h.subs {
		sub.end()
	}
}

// send never blocks.
func (h *ItemHints) send(hint ItemHint) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		if sub.instanceID != hint.InstanceID {
			continue
		}
		select {
		case sub.events <- hint:
		default:
			sub.end()
		}
	}
}

// hintDecision hints at a recorded approval or rejection.
func (s *Service) hintDecision(inst *domain.WorkflowInstance, a *domain.Approval) {
	event := domain.TriggerGateApproved
	if a.Decision == domain.ApprovalDecisionRejected {
		event = domain.TriggerGateRejected
	}
	s.hints.send(ItemHint{InstanceID: inst.ID, WorkItemID: a.WorkItemID, Event: event})
}

// hintItem hints at a stored change of an item that the caller has not read.
func (s *Service) hintItem(ctx context.Context, workItemID, event string) {
	w, err := s.store.GetWorkItem(context.WithoutCancel(ctx), workItemID)
	if err != nil {
		log.Warn("no hint about a change of a work item", "work_item", workItemID, "event", event, "err", err)
		return
	}
	s.hints.send(ItemHint{InstanceID: w.InstanceID, WorkItemID: w.ID, Event: event})
}
