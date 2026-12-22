// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// OfflineMentionEvent is Sharkfin's offline_mention wake event (Sharkfin
// v0.94.0, GET /api/v1/wake/events): someone mentioned a target that has no
// live connection.
type OfflineMentionEvent struct {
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

// WakeAgentRequest asks for a persistent agent to be started.
type WakeAgentRequest struct {
	AgentID     string
	Reason      string
	Channel     string
	MessageID   int64
	RequestedBy string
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
}

// AgentWaker starts a persistent agent (Hive in cluster mode, the local
// container engine in local mode).
type AgentWaker interface {
	WakeAgent(ctx context.Context, req WakeAgentRequest) (WakeAgentResult, error)
}
