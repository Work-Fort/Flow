// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// Release hook delivery states.
const (
	ReleaseHookPending = "pending"
	ReleaseHookQueued  = "queued"
	ReleaseHookFailed  = "failed"
)

// ReleaseHookDelivery is the run of an instance's release hook for one
// upstream event: queueing an update work item in the target instance. Its key
// (instance, event) makes it happen at most once.
type ReleaseHookDelivery struct {
	InstanceID string
	EventID    string
	Tool       string
	Tag        string
	// Status is ReleaseHookPending until the item is queued or queueing failed.
	Status   string
	Attempts int
	// Error is the short reason of a failed delivery.
	Error     string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// ReleaseHookStore records release hook deliveries.
type ReleaseHookStore interface {
	// ClaimReleaseHookDelivery records d as pending and returns true, or
	// returns false and changes nothing when a delivery of the same event to
	// the same instance is already recorded, whatever its state.
	ClaimReleaseHookDelivery(ctx context.Context, d *ReleaseHookDelivery) (bool, error)
	// FinishReleaseHookDelivery saves the status, attempts and error of d.
	FinishReleaseHookDelivery(ctx context.Context, d *ReleaseHookDelivery) error
	// GetReleaseHookDelivery returns ErrNotFound when none is recorded.
	GetReleaseHookDelivery(ctx context.Context, instanceID, eventID string) (*ReleaseHookDelivery, error)
}
