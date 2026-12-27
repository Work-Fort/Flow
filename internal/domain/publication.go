// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
)

// Kinds of a PublicationOperation.
const (
	PublicationPush        = "push"
	PublicationPullRequest = "pull_request"
	PublicationMerge       = "merge"
	// PublicationText changes the text of a pull request. It has no stored
	// operation: whoever asked for it asks again.
	PublicationText = "text"
)

// States of a PublicationOperation.
const (
	PublicationStarted   = "started"
	PublicationSucceeded = "succeeded"
	PublicationFailed    = "failed"
	// PublicationUnknown means that the answer was lost.
	PublicationUnknown = "unknown"
)

// PublicationOperation is one call that changes something on a forge. It is
// stored before the call, so that a lost answer is asked for with the same key.
type PublicationOperation struct {
	// ActionID is also the idempotency key at Combine.
	ActionID    string
	WorkItemID  string
	InstanceID  string
	Kind        string
	State       string
	OperationID string
	// Request is the exact request as ProtoJSON.
	Request   string
	Detail    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// PublicationRevocation is a person's command to end the consent, with the grant
// it was given for. A newer grant is never put in its place.
type PublicationRevocation struct {
	InstanceID     string
	IdempotencyKey string
	CombineKey     string
	GrantID        string
	ActorIssuer    string
	ActorSubject   string
	TeamID         string
	RepoID         string
	AcceptedAt     time.Time
	ConfirmedAt    *time.Time
}

// PublicationPolicyCheck decides on the policies of an instance as they are now.
// merge is nil without a merge policy.
type PublicationPolicyCheck func(pub *flowv1.PublicationPolicy, merge *flowv1.InstanceMergePolicy) error

// PublicationStore stores the policies of instances (what may leave the fort, and
// who may merge) and what was published. A stale revision is refused with
// POLICY_REVISION_STALE (provisioning.Error).
type PublicationStore interface {
	// GetPublicationPolicy returns the default (nothing is published) with
	// revision 0 if none was set.
	GetPublicationPolicy(ctx context.Context, instanceID string) (*flowv1.PublicationPolicy, error)
	SetPublicationPolicy(ctx context.Context, instanceID string, expected int64, p *flowv1.PublicationPolicy) (*flowv1.PublicationPolicy, error)
	// GetMergePolicy returns nil if none was ever set.
	GetMergePolicy(ctx context.Context, instanceID string) (*flowv1.InstanceMergePolicy, error)
	SetMergePolicy(ctx context.Context, instanceID string, expected int64, p commonv1.MergePolicy) (*flowv1.InstanceMergePolicy, error)

	// RevokePublicationConsent ends the consent and stores r with the grant the
	// policy has now, in one transaction. A replay of r.IdempotencyKey changes
	// nothing.
	RevokePublicationConsent(ctx context.Context, r PublicationRevocation) (*flowv1.PublicationPolicy, error)
	ListPendingRevocations(ctx context.Context) ([]PublicationRevocation, error)
	// SetRevocationTarget fills in what was not known when r was accepted.
	SetRevocationTarget(ctx context.Context, r PublicationRevocation) error
	ConfirmRevocation(ctx context.Context, r PublicationRevocation, at time.Time) error

	// GetItemPublication returns ErrNotFound without one. Its version is for
	// PutItemPublication, which refuses another one with ErrStaleWrite; 0 creates.
	GetItemPublication(ctx context.Context, workItemID string) (*flowv1.WorkItemPublication, int64, error)
	FindItemPublication(ctx context.Context, provider, upstreamRepoID string, prNumber int64) (*flowv1.WorkItemPublication, int64, error)
	PutItemPublication(ctx context.Context, p *flowv1.WorkItemPublication, version int64) error

	// BeginPublicationOperation stores op if check allows it, or returns the
	// stored one with the same action. check runs with the policies locked, so
	// nothing begins once a revocation was accepted.
	BeginPublicationOperation(ctx context.Context, op PublicationOperation, check PublicationPolicyCheck) (stored *PublicationOperation, created bool, err error)
	GetPublicationOperation(ctx context.Context, actionID string) (*PublicationOperation, error)
	UpdatePublicationOperation(ctx context.Context, op PublicationOperation) error
	// ListUnsettledPublicationOperations returns those started or unknown.
	ListUnsettledPublicationOperations(ctx context.Context) ([]PublicationOperation, error)
}
