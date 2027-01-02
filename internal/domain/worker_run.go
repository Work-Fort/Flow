// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// WorkerRunOutcome says how a worker run ended.
type WorkerRunOutcome string

const (
	// WorkerRunPending: the worker is being started, or its start is tried again
	// later.
	WorkerRunPending WorkerRunOutcome = "pending"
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
	// WorkerRunPreempted: the worker's host was reclaimed or drained.
	WorkerRunPreempted WorkerRunOutcome = "preempted"
	// WorkerRunFailed: the worker could not be started.
	WorkerRunFailed WorkerRunOutcome = "failed"
	// WorkerRunUnknown: Flow did not see how the worker ended.
	WorkerRunUnknown WorkerRunOutcome = "unknown"
)

// WorkerRun is one attempt to have a worker work on a work item. It is stored as
// pending before the worker starts, so that the worker never names a run that
// Flow does not have. Unlike the audit events it is kept for as long as the item.
type WorkerRun struct {
	// ID is allocated before the worker starts, which gets it as
	// FLOW_WORKER_RUN_ID. Runs from before migration 072 have the ID of their
	// worker_spawned audit event.
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	InstanceID string `json:"instance_id"`
	// ProjectID and TeamID are those of the instance when the run was stored; the
	// worker gets them as FLOW_PROJECT_ID and FLOW_TEAM_ID. A later move of the instance does not change them. Empty in runs from
	// before migration 072.
	ProjectID string `json:"project_id,omitempty"`
	TeamID    string `json:"team_id,omitempty"`
	VMID      string `json:"vm_id,omitempty"`
	// SpawnedAt is when the worker started; until then, when the start was first
	// tried.
	SpawnedAt time.Time `json:"spawned_at"`
	// Model is empty if Flow does not choose the worker's model.
	Model string `json:"model,omitempty"`
	// NodeURL is the runtime node that the worker is on, set right before it is
	// started; a run that is still pending may have a worker there. It is empty
	// if no worker was started, if the runtime has no nodes, and in runs from
	// before migration 079. It names a host, so the API does not return it.
	NodeURL string `json:"-"`
	WorkerRunEnd
}

// WorkerRunEnd is the end of a worker run. A run that has not ended has the
// outcome pending or running and nothing else.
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
	// AddWorkerRun stores a run without an end, as pending if r says so and else
	// as running. Other runs of the item that are still open end with it, with
	// the outcome unknown.
	//
	// A run that is stored already keeps its project and team, which are set in
	// r. As running, it gets r's VM, node, model and, unless it has ended, start time;
	// as pending, it stays as it is.
	AddWorkerRun(ctx context.Context, r *WorkerRun) error
	// SetWorkerRunNode sets the node of a stored run, whether it has started or not.
	SetWorkerRunNode(ctx context.Context, runID, nodeURL string) error
	// EndWorkerRun ends the item's open run. Without one it does nothing, so
	// the first recorded end counts.
	EndWorkerRun(ctx context.Context, workItemID string, end WorkerRunEnd) error
	// ListWorkerRuns returns the item's runs, oldest first.
	ListWorkerRuns(ctx context.Context, workItemID string) ([]*WorkerRun, error)
	// ListOpenWorkerRuns returns the runs of all items that have not ended.
	ListOpenWorkerRuns(ctx context.Context) ([]*WorkerRun, error)
}
