// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"time"
)

// Names of the wake events Flow acts on.
const (
	// WakeEventMention: someone mentioned the target.
	WakeEventMention = "offline_mention"
	// WakeEventChannelMessage: a person posted, without mentioning the target,
	// in a channel whose posts are to wake it.
	WakeEventChannelMessage = "offline_channel_message"
)

// WakeEvent is an event of Sharkfin's wake stream (GET /api/v1/wake/events)
// about a message that is to wake a target without a live connection.
type WakeEvent struct {
	Event          string    `json:"event"`
	Target         string    `json:"target"`
	TargetID       string    `json:"target_id,omitempty"`
	TargetType     string    `json:"target_type,omitempty"`
	ResolvedHandle string    `json:"resolved_handle,omitempty"`
	From           string    `json:"from,omitempty"`
	FromType       string    `json:"from_type,omitempty"`
	Channel        string    `json:"channel"`
	ChannelUUID    string    `json:"channel_uuid,omitempty"`
	ChannelType    string    `json:"channel_type,omitempty"`
	Seq            int64     `json:"seq"`
	MessageID      int64     `json:"message_id,omitempty"`
	Body           string    `json:"body,omitempty"`
	SentAt         time.Time `json:"sent_at,omitempty"`
	// TargetProof is Sharkfin's opaque proof of a WakeEventChannelMessage, for
	// checking the target. Never log it or put it in a notice.
	TargetProof string `json:"-"`
}

// WakeStatus is the uniform "status" of a wake answer (#workfort#1396).
type WakeStatus string

// Wake statuses.
const (
	WakeStatusWaking           WakeStatus = "waking"
	WakeStatusAlreadyRunning   WakeStatus = "already_running"
	WakeStatusDisabled         WakeStatus = "disabled"
	WakeStatusLocked           WakeStatus = "locked"
	WakeStatusNotWakeable      WakeStatus = "not_wakeable"
	WakeStatusCapacityExceeded WakeStatus = "capacity_exceeded"
	WakeStatusNexusUnavailable WakeStatus = "nexus_unavailable"
	WakeStatusDriveAttached    WakeStatus = "drive_attached"
	// WakeStatusHeld: the agent has an open hold, so Flow starts nothing for it.
	WakeStatusHeld WakeStatus = "held"
)

// ErrWakeWithdrawn is returned for a wake whose Recheck failed: the agent is not
// started.
var ErrWakeWithdrawn = errors.New("the wake no longer holds")

// WakeAgentRequest asks for a persistent agent to be started.
type WakeAgentRequest struct {
	AgentID string
	Reason  string
	Channel string
	// Seq is the message's number in Channel, for reactions and notices.
	Seq         int64
	MessageID   int64
	RequestedBy string
	// RequestedAt is when the wake was asked for; zero means now.
	RequestedAt time.Time
	// Recheck, when set, reports whether the wake still holds. Whoever makes the
	// request wait asks it right before the start, and answers
	// ErrWakeWithdrawn if it doesn't.
	Recheck func(ctx context.Context) bool
}

// WakeAgentResult is a structured wake answer. A result is returned (with a
// nil error) for every status of the contract, including refusals; an error
// means the answer was not understood or never arrived.
type WakeAgentResult struct {
	Status    WakeStatus
	AgentID   string
	NexusVMID string
	Recreated bool
	// RetryAfter is set with WakeStatusCapacityExceeded.
	RetryAfter time.Duration
	// Error is the backend's explanation of a refusal.
	Error string
	// HTTPStatus is the backend's status code, when it has one.
	HTTPStatus int
	// Pending is set when Flow stored the refused wake and tries it again by
	// itself. It may be set together with an error.
	Pending bool
}

// PendingWake is a refused wake of an agent that Flow tries again until the
// agent starts, cannot be woken, or the wake is too old.
type PendingWake struct {
	AgentID string
	// ID identifies this wait in the idempotency keys of its notices.
	ID string
	// Reason to RequestedBy are those of the WakeAgentRequest; Channel is empty
	// for a wake that no message asked for.
	Reason      string
	Channel     string
	Seq         int64
	MessageID   int64
	RequestedBy string
	// Status is the last answer, empty when there was none (an error).
	Status    WakeStatus
	LastError string
	// Failures counts the transient failures in a row.
	Failures  int
	FirstSeen time.Time
	// RequestedAt is when the wake was last asked for; its age counts from it.
	RequestedAt time.Time
	// HoldSince is when new workers began to wait for sleeping agents, this one
	// or others that were refused before it; zero if this wake never waited for
	// room. They wait for a limited time from then on.
	HoldSince   time.Time
	NextRetryAt time.Time
	// Announced: the waiting notice was posted. HoldEnded: workers start
	// again although the wake still waits for room.
	Announced bool
	HoldEnded bool
}

// WaitsForRoom reports whether the last answer was that there is no capacity.
func (w *PendingWake) WaitsForRoom() bool { return w.Status == WakeStatusCapacityExceeded }

// AgentWaker starts a persistent agent (Hive in cluster mode, the local
// container engine in local mode).
type AgentWaker interface {
	WakeAgent(ctx context.Context, req WakeAgentRequest) (WakeAgentResult, error)
}
