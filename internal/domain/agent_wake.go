// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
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

// UnmarshalJSON accepts seq and message_id as numbers and as strings
// (#workfort#2019).
func (e *OfflineMentionEvent) UnmarshalJSON(data []byte) error {
	type plain OfflineMentionEvent // without this method
	// The outer fields take precedence over the embedded ones.
	var wire struct {
		plain
		Seq       flexInt64 `json:"seq"`
		MessageID flexInt64 `json:"message_id"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*e = OfflineMentionEvent(wire.plain)
	e.Seq, e.MessageID = int64(wire.Seq), int64(wire.MessageID)
	return nil
}

// flexInt64 is an integer sent as a JSON number or as a string holding one.
type flexInt64 int64

func (n *flexInt64) UnmarshalJSON(b []byte) error {
	raw := string(b)
	if raw == "null" {
		return nil
	}
	if len(raw) >= 2 && raw[0] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		// encoding/json adds the field's name to this error type.
		return &json.UnmarshalTypeError{Value: "non-integer value", Type: reflect.TypeFor[int64]()}
	}
	*n = flexInt64(v)
	return nil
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
	AgentID string
	Reason  string
	Channel string
	// Seq is the message's number in Channel, for reactions and notices.
	Seq         int64
	MessageID   int64
	RequestedBy string
	// RequestedAt is when the wake was asked for; zero means now.
	RequestedAt time.Time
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
