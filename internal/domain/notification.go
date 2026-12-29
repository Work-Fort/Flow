// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// Kinds of a stored notification row.
const (
	// NotificationKindNotification is a notification shown to its
	// recipients (a workfort.common.v1.Notification frame).
	NotificationKindNotification = "notification"
	// NotificationKindDismiss dismisses, for its recipients, every
	// notification of its channel up to and including UpToID (a
	// workfort.common.v1.NotificationDismissed frame).
	NotificationKindDismiss = "dismiss"
)

// Urgencies of a notification (workfort.common.v1.Notification.urgency).
const (
	NotificationUrgencyActive  = "active"
	NotificationUrgencyPassive = "passive"
)

// Actions a notification asks of its recipients.
const (
	NotificationActionAssigned = "assigned"
	NotificationActionApproval = "approval"
)

// Notification is a row of the notification stream of
// GET /v1/notifications/subscribe: a notification or a dismiss.
//
// Its recipients are RecipientPrincipal (a principal or username) or the
// holders of TargetRole (a gate's approver role). A dismiss with neither is
// for everyone who may read the work item.
type Notification struct {
	// ID is monotonic; the store assigns it.
	ID                 int64
	Kind               string
	RecipientPrincipal string
	TargetRole         string
	ProjectID          string
	InstanceID         string
	WorkItemID         string
	// Channel is the work item ID: dismisses match notifications by it.
	Channel string
	Title   string
	Body    string
	Urgency string
	Route   string
	// Action is what a notification asks of its recipients
	// (NotificationActionAssigned or NotificationActionApproval).
	Action string
	// StepID is the step the work item was at when it was notified.
	StepID string
	// UpToID is, for a dismiss, the last notification it dismisses.
	UpToID int64
	SentAt time.Time
	// DismissedAt is set on a notification once dismissed for all of its
	// recipients, so that fresh subscribers do not see it.
	DismissedAt *time.Time
	// Provisioning is the progress of a run that sets up a project. It is never
	// stored: a client that misses one reads the run.
	Provisioning *ProvisioningProgress
	// Ceremony is a hardware-key ceremony that is new or changed its state. It is
	// never stored: a client that misses one reads the ceremony.
	Ceremony *CeremonyRequest
}

// NotificationDismissFilter selects the active notifications of a work item
// to dismiss.
type NotificationDismissFilter struct {
	WorkItemID string
	// Principals, when set, selects only notifications to one of them
	// (compared case-insensitively).
	Principals []string
	// RolesOnly selects only notifications to role holders.
	RolesOnly bool
}

// NotificationQuery selects notification rows, ascending by ID.
type NotificationQuery struct {
	// AfterID returns rows with a greater ID.
	AfterID int64
	// ActiveOnly returns only notifications (no dismisses) not yet dismissed.
	ActiveOnly bool
	// WorkItemID, when set, returns only rows of that work item.
	WorkItemID string
	// Recipients and Roles, when either is set, return only rows to one of these
	// principals (compared case-insensitively) or to the holders of one of these
	// roles.
	Recipients, Roles []string
	// Limit caps the rows returned (<= 0: no cap).
	Limit int
}

// NotificationStore persists the notification stream.
type NotificationStore interface {
	// CreateNotification stores n and sets n.ID.
	CreateNotification(ctx context.Context, n *Notification) error
	// DismissNotifications marks the active notifications f selects
	// dismissed at at, and returns the greatest ID it marked (0 if none).
	DismissNotifications(ctx context.Context, f NotificationDismissFilter, at time.Time) (int64, error)
	// ListNotifications returns the rows q selects, ascending by ID.
	ListNotifications(ctx context.Context, q NotificationQuery) ([]*Notification, error)
	// LatestNotificationID returns the greatest ID, 0 without rows. Rows become
	// visible in the order of their IDs, so none up to it can still appear.
	LatestNotificationID(ctx context.Context) (int64, error)
}
