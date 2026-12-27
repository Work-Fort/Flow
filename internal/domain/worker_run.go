// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// WorkerRunOutcome says how a worker run ended.
type WorkerRunOutcome string

const (
	WorkerRunRunning WorkerRunOutcome = "running"
	// WorkerRunHandedIn: the item moved on out of its worker steps.
	WorkerRunHandedIn WorkerRunOutcome = "handed_in"
	// WorkerRunWithdrawn: the item left its worker steps without a hand-in, for
	// example back to triage, or closed by a merge.
	WorkerRunWithdrawn WorkerRunOutcome = "withdrawn"
	// WorkerRunStopped: an operator stopped or restarted the worker.
	WorkerRunStopped WorkerRunOutcome = "stopped"
	// WorkerRunTimeout: the worker reached a time limit, its own or the runtime's.
	WorkerRunTimeout WorkerRunOutcome = "timeout"
	// WorkerRunCrashed: the worker ended or vanished while its item needed it.
	WorkerRunCrashed WorkerRunOutcome = "crashed"
	// WorkerRunUnknown: Flow did not see how the worker ended.
	WorkerRunUnknown WorkerRunOutcome = "unknown"
)

// WorkerRun is one started worker of a work item. Unlike the audit events it is
// kept for as long as the item.
type WorkerRun struct {
	// ID is allocated before the worker starts, which gets it as
	// FLOW_WORKER_RUN_ID. Runs from before migration 072 have the ID of their
	// worker_spawned audit event.
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	InstanceID string `json:"instance_id"`
	// ProjectID and TeamID are those of the instance when the worker started;
	// a later move of the instance does not change them. Empty in runs from
	// before migration 072.
	ProjectID string    `json:"project_id,omitempty"`
	TeamID    string    `json:"team_id,omitempty"`
	VMID      string    `json:"vm_id,omitempty"`
	SpawnedAt time.Time `json:"spawned_at"`
	// Model is empty if Flow does not choose the worker's model.
	Model string `json:"model,omitempty"`
	WorkerRunEnd
}

// WorkerRunEnd is the end of a worker run. A run that has not ended has the
// outcome running and nothing else.
type WorkerRunEnd struct {
	Outcome WorkerRunOutcome `json:"outcome"`
	// EndedAt is when the item left its worker steps, when the stop was
	// requested, or when the worker died.
	EndedAt *time.Time `json:"ended_at,omitempty"`
	// EndedBy is the operator who stopped or restarted the worker.
	EndedBy string `json:"ended_by,omitempty"`
	// TransitionID is the transition that ended the run.
	TransitionID string `json:"transition_id,omitempty"`
	ExitCode     *int   `json:"exit_code,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// WorkerRunStore persists the worker runs of work items.
type WorkerRunStore interface {
	// AddWorkerRun stores a new run without an end. Runs of the item that are
	// still open end with it, with the outcome unknown.
	AddWorkerRun(ctx context.Context, r *WorkerRun) error
	// EndWorkerRun ends the item's open run. Without one it does nothing, so
	// the first recorded end counts.
	EndWorkerRun(ctx context.Context, workItemID string, end WorkerRunEnd) error
	// ListWorkerRuns returns the item's runs, oldest first.
	ListWorkerRuns(ctx context.Context, workItemID string) ([]*WorkerRun, error)
}
