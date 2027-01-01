// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// DefaultWorkerLease is how long the lease of a worker without a time limit
// lasts, and for how long the lease of a running worker is renewed.
const DefaultWorkerLease = 24 * time.Hour

// WorkerLeaseRenewBefore is the time left at which the lease of a running worker
// is renewed.
const WorkerLeaseRenewBefore = DefaultWorkerLease / 2

// WorkerPlacement is where a launcher put a worker that it is about to start.
// The fields are empty if the runtime has no such ID.
type WorkerPlacement struct {
	// NodeURL is the node as WorkerHandle.Node names it.
	NodeURL string
	// NodeID is the runtime's own ID of the node, not its URL.
	NodeID string
	// SecretsDriveID is the ID of the drive with the worker's credential, which
	// no other attempt has.
	SecretsDriveID string
}

// WorkerLease says that a worker attempt may run, as what and where. Hive reads
// it before it issues a certificate for the attempt.
type WorkerLease struct {
	// AttemptID is the spawn attempt (WorkerSpec.SpawnAttemptID).
	AttemptID  string
	WorkItemID string
	// AgentID is the Hive ID of the agent that the worker runs as.
	AgentID string
	// Generation is at least 1, and higher each time the attempt gets another
	// lease. The store sets it.
	Generation     uint64
	NodeID         string
	SecretsDriveID string
	GrantedAt      time.Time
	ExpiresAt      time.Time
	// EndedAt is when the attempt was stopped, died or failed to start.
	EndedAt *time.Time
	// StopRequested says that a teardown of the item's worker is stored. It
	// counts before EndedAt is set. The store sets it.
	StopRequested bool
}

// Complete reports whether l names everything a lease binds.
func (l *WorkerLease) Complete() bool {
	return l.AttemptID != "" && l.WorkItemID != "" && l.AgentID != "" && l.NodeID != "" && l.SecretsDriveID != "" && !l.ExpiresAt.IsZero()
}

// ActiveAt reports whether the lease counts at now. Whatever is missing or
// unclear makes it inactive.
func (l *WorkerLease) ActiveAt(now time.Time) bool {
	return l != nil && l.Complete() && l.Generation > 0 && l.EndedAt == nil && !l.StopRequested && now.Before(l.ExpiresAt)
}

// WorkerLeaseStore persists the leases of worker attempts, for as long as their
// work item.
type WorkerLeaseStore interface {
	// GrantWorkerLease stores an open lease for l's attempt and sets
	// l.Generation: 1, or one more than the attempt's earlier lease, which it
	// replaces. Open leases of the item's other attempts end with it. A lease
	// that isn't complete is ErrValidation.
	GrantWorkerLease(ctx context.Context, l *WorkerLease) error
	// EndWorkerLeases ends the open leases of a work item. The first end counts.
	EndWorkerLeases(ctx context.Context, workItemID string, at time.Time) error
	// RenewWorkerLease moves the end of the open lease of a work item to until if
	// it is before renewBefore, and reports whether it did. A lease that was ended
	// stays so.
	RenewWorkerLease(ctx context.Context, workItemID string, renewBefore, until time.Time) (bool, error)
	// GetWorkerLease returns ErrNotFound for an attempt that never had a lease.
	GetWorkerLease(ctx context.Context, attemptID string) (*WorkerLease, error)
}
