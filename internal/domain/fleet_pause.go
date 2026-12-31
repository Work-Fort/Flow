// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// AgentPauseMode says what a pause does to a turn that is running.
type AgentPauseMode string

const (
	// AgentPauseAfterTurn lets the turn finish. Nothing new starts.
	AgentPauseAfterTurn AgentPauseMode = "after_turn"
	// AgentPauseImmediate stops the turn and what its tools run.
	AgentPauseImmediate AgentPauseMode = "immediate"
)

// AgentPauseState is Hive's pause of one scope, or of several combined.
type AgentPauseState struct {
	Paused bool           `json:"paused,omitempty"`
	Mode   AgentPauseMode `json:"mode,omitempty"`
	// LastStopRevision is the revision of the last immediate pause. It stays after a resume.
	LastStopRevision uint64 `json:"last_stop_revision,omitempty"`
	Reason           string `json:"reason,omitempty"`
}

// Immediate reports whether running turns are stopped.
func (s AgentPauseState) Immediate() bool { return s.Paused && s.Mode == AgentPauseImmediate }

// Combine returns the state of something that both s and o cover: it is paused while
// either is, and an immediate pause goes before one after the turn.
func (s AgentPauseState) Combine(o AgentPauseState) AgentPauseState {
	out := s
	if o.Paused && (!s.Paused || o.Immediate() && !s.Immediate()) {
		out = o
	}
	out.LastStopRevision = max(s.LastStopRevision, o.LastStopRevision)
	return out
}

// FleetPause is what Flow uses of Hive's pauses: that of the Fort and those of teams.
// Pauses of single agents are for the agents' own runners.
type FleetPause struct {
	// Revision only goes up, and with every change of any pause.
	Revision uint64          `json:"revision"`
	Fort     AgentPauseState `json:"fort"`
	// Teams has the paused teams by Hive team ID.
	Teams map[string]AgentPauseState `json:"teams,omitempty"`
	// StopsDone is the revision up to which Flow acted on stops. Nil: it never did.
	// Only Flow's own store has it.
	StopsDone *uint64 `json:"stops_done,omitempty"`
}

// FleetPauseSource reads Hive's pauses.
type FleetPauseSource interface {
	// ReadFleetPause returns the pauses now. ErrNotFound: this Hive has none yet.
	ReadFleetPause(ctx context.Context) (*FleetPause, error)
	// WatchFleetPause waits until the revision is higher than after. It returns nil if
	// Hive ended the wait without a change.
	WatchFleetPause(ctx context.Context, after uint64) (*FleetPause, error)
}

// WorkerPauseHold is Flow's record that Hive's pause holds a worker's VMs. It is
// independent of a Hold of the same worker, and each is released on its own.
type WorkerPauseHold struct {
	WorkItemID string
	// VMID is the held worker VM, and VMGeneration its hold in Nexus: nil until Nexus
	// confirmed it.
	VMID         string
	VMGeneration *uint32
	// NexusHoldID is the hold ID that Nexus answered with. It is another one if the VM
	// was held already.
	NexusHoldID string
	// VMPaused: Nexus froze the VM during the hold, so the release stops it.
	VMPaused  bool
	CreatedAt time.Time
}

// FleetPauseStore keeps what Flow has to know about Hive's pauses after a restart.
type FleetPauseStore interface {
	// GetFleetPause returns the pauses that Flow last knew, or ErrNotFound.
	GetFleetPause(ctx context.Context) (*FleetPause, error)
	PutFleetPause(ctx context.Context, p FleetPause) error
	// GetWorkerPauseHold returns ErrNotFound if the pause doesn't hold the worker.
	GetWorkerPauseHold(ctx context.Context, workItemID string) (*WorkerPauseHold, error)
	ListWorkerPauseHolds(ctx context.Context) ([]WorkerPauseHold, error)
	// PutWorkerPauseHold adds or replaces the record of h.WorkItemID.
	PutWorkerPauseHold(ctx context.Context, h WorkerPauseHold) error
	DeleteWorkerPauseHold(ctx context.Context, workItemID string) error
}
