// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"
)

// Worker runtime states reported by WorkerInspector implementations. Drivers
// pass their runtime's own state string through; these are the values Flow
// interprets.
const (
	WorkerStateRunning = "running"
	WorkerStateStopped = "stopped"
	WorkerStateExited  = "exited"
	WorkerStateFailed  = "failed"
	// WorkerStateMissing is never returned by a driver (it returns
	// ErrNotFound); Flow reports it for a worker that no longer exists.
	WorkerStateMissing = "missing"
)

// WorkerStateDead reports whether state means the worker is no longer
// running and will not come back by itself.
func WorkerStateDead(state string) bool {
	switch state {
	case WorkerStateStopped, WorkerStateExited, WorkerStateFailed, "crashed", "error", "dead":
		return true
	}
	return false
}

// Worker event types delivered by WorkerEventWatcher.
const (
	WorkerEventExited = "exited"
	WorkerEventReaped = "reaped"
	// WorkerEventPreempted and WorkerEventInterrupted say that the worker's host is
	// being reclaimed or drained. The worker may still run.
	WorkerEventPreempted   = "preempted"
	WorkerEventInterrupted = "interrupted"
)

// LocalWorkerPrincipalPrefix starts the identity of every worker on the local
// Docker/Podman runtime. The rest names its work item.
const LocalWorkerPrincipalPrefix = "local-worker-"

// ClusterWorkerPrincipalPrefix starts the identity of a worker that runs under
// the name of its VM.
const ClusterWorkerPrincipalPrefix = "worker-wi-"

// LocalWorkerPrincipal is the identity that a work item's local worker uses on
// every service. Principals are hyphen-only: wi_ab12 becomes
// local-worker-wi-ab12.
func LocalWorkerPrincipal(workItemID string) string {
	return LocalWorkerPrincipalPrefix + strings.ReplaceAll(workItemID, "_", "-")
}

// ErrWorkerCapacity means a runtime node is at its VM limit or short of
// memory. The spawn can succeed later, once a VM on that node is removed.
var ErrWorkerCapacity = errors.New("worker capacity exhausted")

// WorkerCapacityError is an ErrWorkerCapacity that names the full nodes.
type WorkerCapacityError struct {
	Nodes []string
	Err   error
}

func (e *WorkerCapacityError) Error() string        { return e.Err.Error() }
func (e *WorkerCapacityError) Unwrap() error        { return e.Err }
func (e *WorkerCapacityError) Is(target error) bool { return target == ErrWorkerCapacity }

// ErrLogsUnavailable means the runtime cannot return a worker's logs: the
// worker is gone, or the runtime does not support log retrieval.
var ErrLogsUnavailable = errors.New("worker logs unavailable")

// ErrWorkerEventsUnsupported means the runtime has no worker event stream.
var ErrWorkerEventsUnsupported = errors.New("worker events unsupported")

// ErrWorkerHeartbeatUnsupported means the runtime node has no worker heartbeat.
var ErrWorkerHeartbeatUnsupported = errors.New("worker heartbeat unsupported")

// WorkerStatus is the live state of one work item's worker runtime.
type WorkerStatus struct {
	WorkItemID   string     `json:"work_item_id"`
	VMName       string     `json:"vm_name"`
	VMID         string     `json:"vm_id,omitempty"`
	Node         string     `json:"node,omitempty"`
	State        string     `json:"state"`
	WorkDrive    string     `json:"work_drive,omitempty"`
	SecretsDrive string     `json:"secrets_drive,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	StoppedAt    *time.Time `json:"stopped_at,omitempty"`
	LastExitCode *int       `json:"last_exit_code,omitempty"`
	ExitReason   string     `json:"exit_reason,omitempty"`
}

// WorkerLogsOpts selects which worker logs to return.
type WorkerLogsOpts struct {
	// Tail limits output to the last Tail lines; 0 means the runtime default.
	Tail int
	// Follow keeps the stream open for new output until ctx ends.
	Follow bool
}

// WorkerEvent is a lifecycle notification from the worker runtime.
type WorkerEvent struct {
	Type   string // one of the WorkerEvent constants
	VMName string
	VMID   string
	// WorkItemID is empty when the driver cannot map the VM to a work item.
	WorkItemID string
	Node       string
	ExitCode   *int
	Reason     string
	Timestamp  time.Time

	// FortID, RunID (WorkerSpec.RunID) and SpawnAttemptID name the worker more
	// closely. They are empty if the runtime did not say; an event whose value is
	// not the current worker's is ignored.
	FortID         string
	RunID          string
	SpawnAttemptID string
	// Checkpoint is the worker's receipt for its unpushed work, if it came along.
	Checkpoint *CheckpointReceipt
}

// Announced reports whether the event comes before the worker's end, which another
// event reports.
func (e *WorkerEvent) Announced() bool {
	return e.Type == WorkerEventPreempted || e.Type == WorkerEventInterrupted
}

// Preempted reports whether the event says that the worker's host was, or is being,
// taken away.
func (e *WorkerEvent) Preempted() bool {
	return e.Announced() || WorkerPreempted(e.Reason)
}

// WorkerInspector is an optional extension of WorkerLauncher that reports on
// a work item's worker. Every runtime that launches workers should implement
// it.
type WorkerInspector interface {
	// InspectWorker returns ErrNotFound when the worker does not exist on
	// any candidate node.
	InspectWorker(ctx context.Context, workItemID, nodeURL string) (WorkerStatus, error)
	// WorkerLogs returns ErrNotFound when the worker does not exist and
	// ErrLogsUnavailable when the runtime cannot serve its logs.
	WorkerLogs(ctx context.Context, workItemID, nodeURL string, opts WorkerLogsOpts) (io.ReadCloser, error)
}

// WorkerHeartbeater is an optional extension of WorkerLauncher for runtimes
// that remove workers they consider idle.
type WorkerHeartbeater interface {
	// HeartbeatWorker resets the idle timer of a worker that InspectWorker
	// just reported running. It returns ErrWorkerHeartbeatUnsupported when
	// the worker's node cannot do that.
	HeartbeatWorker(ctx context.Context, st WorkerStatus) error
}

// WorkerEventWatcher is an optional extension of WorkerLauncher that pushes
// worker exit and reap events. The channel closes when ctx ends. Periodic
// inspection remains the fallback, so an implementation may silently deliver
// nothing when its runtime has no event stream.
type WorkerEventWatcher interface {
	WatchWorkerEvents(ctx context.Context, nodeURL string) (<-chan WorkerEvent, error)
}
