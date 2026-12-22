// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Hold target kinds. A worker's target ID is "wkr_<work item ID>", a
// persistent agent's is its Hive agent ID.
const (
	HoldTargetWorker = "worker"
	HoldTargetAgent  = "agent"
)

// Hold states.
const (
	HoldAccepted          = "accepted"
	HoldHolding           = "holding"
	HoldQuiesced          = "quiesced"
	HoldPartial           = "partial"
	HoldPausedUnconfirmed = "paused_unconfirmed"
	HoldReleased          = "released"
)

// HoldOriginFlow marks holds created through Flow's own API.
const HoldOriginFlow = "flow"

// HoldConflict codes.
const (
	HoldConflictStaleGeneration = "stale_generation"
	HoldConflictAlreadyReleased = "already_released"
)

// HoldConflictError is a refused release. Hold is the stored hold.
type HoldConflictError struct {
	Code string
	Hold *Hold
}

func (e *HoldConflictError) Error() string { return "hold conflict: " + e.Code }

// ErrHoldConflict matches every *HoldConflictError with errors.Is.
var ErrHoldConflict = errors.New("hold conflict")

func (e *HoldConflictError) Is(target error) bool { return target == ErrHoldConflict }

// HoldActor is who did something to a hold: a person, or the delegate
// service acting for one.
type HoldActor struct {
	ID       string `json:"id,omitempty"`
	Username string `json:"username,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Subject  string `json:"subject,omitempty"`
}

// IsZero reports whether a names nobody.
func (a HoldActor) IsZero() bool { return a == HoldActor{} }

// HoldDelivery is the delivery status of a hold to the runner or the VM.
type HoldDelivery struct {
	Status       string     `json:"status,omitempty"`
	Detail       string     `json:"detail,omitempty"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
	VMGeneration *uint32    `json:"vm_hold_generation,omitempty"`
}

// Hold pauses an agent or worker. It holds no prompts and no secrets.
type Hold struct {
	ID         string
	TargetKind string
	TargetID   string
	// Generation counts the holds of a target: each new hold gets the next
	// one, and a number is never reused.
	Generation uint32
	State      string
	Actor      HoldActor
	Delegate   HoldActor // zero unless a delegate service acted for Actor
	Reason     string
	// AttemptID names the target's attempt when the hold was created.
	AttemptID        string
	Runner           HoldDelivery
	VM               HoldDelivery
	Origin           string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	ReleasedAt       *time.Time
	ReleasedBy       HoldActor
	ReleasedDelegate HoldActor
}

// Open reports whether h is not released.
func (h *Hold) Open() bool { return h.State != HoldReleased }

// Target is h's target in the "<kind>:<id>" form.
func (h *Hold) Target() string { return h.TargetKind + ":" + h.TargetID }

// WorkerHoldTarget is the hold target of a work item's worker.
func WorkerHoldTarget(workItemID string) string {
	return HoldTargetWorker + ":wkr_" + workItemID
}

// AgentHoldTarget is the hold target of a persistent agent.
func AgentHoldTarget(hiveAgentID string) string { return HoldTargetAgent + ":" + hiveAgentID }

// ParseHoldTarget splits "<kind>:<id>" and checks it.
func ParseHoldTarget(s string) (kind, id string, err error) {
	kind, id, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return "", "", fmt.Errorf("%w: hold target must be <kind>:<id>", ErrValidation)
	}
	return kind, id, ValidateHoldTarget(kind, id)
}

// ValidateHoldTarget checks a target kind and ID.
func ValidateHoldTarget(kind, id string) error {
	switch kind {
	case HoldTargetWorker:
		if !strings.HasPrefix(id, "wkr_") || len(id) == len("wkr_") {
			return fmt.Errorf("%w: a worker target ID is wkr_<work item ID>", ErrValidation)
		}
	case HoldTargetAgent:
		if id == "" {
			return fmt.Errorf("%w: an agent target needs its Hive agent ID", ErrValidation)
		}
	default:
		return fmt.Errorf("%w: hold target kind must be worker or agent", ErrValidation)
	}
	if len(id) > 200 || strings.ContainsAny(id, " \t\r\n:") {
		return fmt.Errorf("%w: invalid hold target ID", ErrValidation)
	}
	return nil
}

// HoldStore keeps holds. Holds are never deleted.
type HoldStore interface {
	// CreateHold stores h with the target's next generation, unless the
	// target already has an open hold: then it returns that one and false.
	CreateHold(ctx context.Context, h *Hold) (stored *Hold, created bool, err error)
	// GetHold returns ErrNotFound for an unknown ID.
	GetHold(ctx context.Context, id string) (*Hold, error)
	// ActiveHold returns the open hold of a target, or ErrNotFound.
	ActiveHold(ctx context.Context, kind, id string) (*Hold, error)
	// ReleaseHold releases hold id if generation matches its generation and it
	// is open; otherwise it returns a *HoldConflictError.
	ReleaseHold(ctx context.Context, id string, generation uint32, by, delegate HoldActor, at time.Time) (*Hold, error)
}
