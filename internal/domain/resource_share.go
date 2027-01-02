// SPDX-License-Identifier: Apache-2.0
package domain

import "time"

// Actions of a resource share event.
const (
	ResourceShared  = "shared"
	ResourceRevoked = "revoked"
)

// ResourceShareKey identifies one grant or lease of a resource to an agent.
// There is at most one notice of each action for it.
type ResourceShareKey struct {
	// SourceService is the authenticated service that owns the resource.
	SourceService string
	ResourceID    string
	// RecipientAgentID is the canonical Hive agent ID.
	RecipientAgentID string
	// Version is the source service's opaque version of the grant.
	Version string
}

// ResourceShareRecord is what Flow keeps of a ResourceShareKey. It outlives the
// wakes, so that a late retry doesn't tell the agent again.
type ResourceShareRecord struct {
	// SharedWakeID and RevokedWakeID are the wakes that told the agent, or empty.
	SharedWakeID  string
	RevokedWakeID string
	// RevokedAt is when the access was first reported as revoked, or nil.
	RevokedAt *time.Time
}
