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
	// Issuer is the exact verified OIDC issuer that Subject, then the raw sub,
	// belongs to. Only set for a person that a delegate service named: it is
	// never guessed, so other and older records have none.
	Issuer string `json:"issuer,omitempty"`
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
	// UpdateHold runs fn on the stored open hold of the given generation and
	// stores its state, deliveries, attempt and updated time when fn reports a
	// change. A released hold or another generation is a *HoldConflictError.
	UpdateHold(ctx context.Context, id string, generation uint32, fn func(*Hold) (bool, error)) (*Hold, error)
	HoldAttemptStore
}

// HoldOriginNexus marks a hold Flow learned of from a Nexus VM hold event.
const HoldOriginNexus = "nexus"

// HoldConflictAttemptMismatch refuses a runner ack from another attempt.
const HoldConflictAttemptMismatch = "attempt_mismatch"

// Runner statuses of workfort.adjutant.v1.RunnerControlStatus.
const (
	RunnerStatusAccepted = "accepted"
	RunnerStatusHolding  = "holding"
	RunnerStatusQuiesced = "quiesced"
	RunnerStatusPartial  = "partial"
	RunnerStatusReleased = "released"
	RunnerStatusRefused  = "refused"
)

// HoldAttempt is the current attempt of a hold target: a worker's spawn
// attempt and Nexus VM, or a persistent agent's runner incarnation.
type HoldAttempt struct {
	TargetKind     string
	TargetID       string
	SpawnAttemptID string
	VMID           string
	IncarnationID  string
	// AwaitStop is set when a paused_unconfirmed hold of the attempt was
	// released: nothing starts for the target until Nexus reports its VM
	// stopped (or deleted). A new attempt clears it.
	AwaitStop bool
	UpdatedAt time.Time
}

// Key is the attempt in the form a hold stores in AttemptID:
// "worker:<spawn attempt ID>/<VM ID>" or "agent:<incarnation ID>".
func (a *HoldAttempt) Key() string {
	if a == nil {
		return ""
	}
	if a.TargetKind == HoldTargetAgent {
		if a.IncarnationID == "" {
			return ""
		}
		return "agent:" + a.IncarnationID
	}
	if a.SpawnAttemptID == "" {
		return ""
	}
	return "worker:" + a.SpawnAttemptID + "/" + a.VMID
}

// holdRank orders the open states. A runner ack only moves a hold up.
func holdRank(state string) int {
	switch state {
	case HoldAccepted:
		return 0
	case HoldHolding:
		return 1
	case HoldPartial, HoldPausedUnconfirmed:
		return 2
	case HoldQuiesced:
		return 3
	}
	return -1
}

// ApplyRunnerStatus applies a runner ack to the open hold h and reports
// whether h changed. Acks only move holding, quiesced, partial and refused
// forward: they never release, shorten or reopen a hold. A paused VM's runner
// cannot confirm anything, so paused_unconfirmed stays.
func ApplyRunnerStatus(h *Hold, status, reason, detail string, at time.Time) (bool, error) {
	if !h.Open() {
		return false, &HoldConflictError{Code: HoldConflictAlreadyReleased, Hold: h}
	}
	at = at.UTC()
	note := func(st string) {
		d := strings.TrimSpace(detail)
		if reason != "" {
			d = strings.TrimSpace(reason + ": " + d)
		}
		h.Runner = HoldDelivery{Status: st, Detail: strings.TrimSuffix(d, ":"), UpdatedAt: &at, VMGeneration: h.Runner.VMGeneration}
		h.UpdatedAt = at
	}
	var next string
	switch status {
	case RunnerStatusAccepted:
		if h.Runner.Status != "" {
			return false, nil
		}
		note(status)
		return true, nil
	case RunnerStatusRefused:
		if h.Runner.Status == RunnerStatusRefused {
			return false, nil
		}
		note(status) // the hold stays: Nexus holds the VM whatever the runner says
		return true, nil
	case RunnerStatusHolding:
		next = HoldHolding
	case RunnerStatusQuiesced:
		next = HoldQuiesced
	case RunnerStatusPartial:
		next = HoldPartial
	case RunnerStatusReleased:
		return false, fmt.Errorf("%w: a runner never releases a hold", ErrValidation)
	default:
		return false, fmt.Errorf("%w: unknown runner status %q", ErrValidation, status)
	}
	if h.State == HoldPausedUnconfirmed || holdRank(next) <= holdRank(h.State) {
		return false, nil
	}
	h.State = next
	note(status)
	return true, nil
}

// HoldAttemptStore keeps the current attempt of each hold target.
type HoldAttemptStore interface {
	// PutHoldAttempt replaces a target's attempt.
	PutHoldAttempt(ctx context.Context, a HoldAttempt) error
	// GetHoldAttempt returns ErrNotFound when the target has none.
	GetHoldAttempt(ctx context.Context, kind, id string) (*HoldAttempt, error)
	// HoldAttemptByVM returns the attempt running in a Nexus VM, or ErrNotFound.
	HoldAttemptByVM(ctx context.Context, vmID string) (*HoldAttempt, error)
	// ListHoldAttemptsAwaitingStop returns the attempts with AwaitStop set.
	ListHoldAttemptsAwaitingStop(ctx context.Context) ([]HoldAttempt, error)
}
