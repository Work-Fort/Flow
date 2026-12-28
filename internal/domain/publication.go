// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"time"
)

// PublicationApprovalMode is who has to approve what leaves the fort. The
// numbers are those of workfort.flow.v1.PublicationApprovalMode.
type PublicationApprovalMode int32

// Approval modes.
const (
	PublicationApprovalUnspecified PublicationApprovalMode = iota
	PublicationApprovalHumanEachChange
	PublicationApprovalLeadReviewed
)

// MergePolicy is who may merge. The numbers are stored: they are those of
// workfort.common.v1.MergePolicy.
type MergePolicy int32

// Merge policies.
const (
	MergePolicyUnspecified MergePolicy = iota
	MergePolicyLeadApproves
	MergePolicyHumanOnly
	MergePolicyUpstreamOnly
)

// PublicationState is how far the publication of a work item got. The numbers
// are those of workfort.flow.v1.PublicationState.
type PublicationState int32

// States of a WorkItemPublication.
const (
	PublicationStateUnspecified PublicationState = iota
	PublicationStateWaitingForApproval
	PublicationStateApproved
	PublicationStateBranchPublishedPRNotOpened
	PublicationStatePROpen
	PublicationStateMerged
	PublicationStateClosed
	PublicationStateUnknownOutcome
)

// PublicationTarget is where an instance publishes to.
type PublicationTarget struct {
	Provider               string
	UpstreamRepoID         string
	ForkRepoID             string
	ForkVerified           bool
	UpstreamBaseRef        string
	PublishingAccountID    string
	PublishingAccountLogin string
	Visibility             string
	UpstreamName           string
	ForkName               string
	ForkVisibility         string
}

// PublicationPolicy is what may leave the fort from an instance. Times that are
// not set are zero.
type PublicationPolicy struct {
	Revision     int64
	ApprovalMode PublicationApprovalMode
	// Target is nil while publishing is off.
	Target                *PublicationTarget
	PublishGrantID        string
	PublishGrantRevision  int64
	ConsentedByIssuer     string
	ConsentedBySubject    string
	ConsentedAt           time.Time
	ConsentRevokedAt      time.Time
	RevocationConfirmedAt time.Time
}

// TargetOrEmpty returns the target, or an empty one while there is none.
func (p *PublicationPolicy) TargetOrEmpty() PublicationTarget {
	if p == nil || p.Target == nil {
		return PublicationTarget{}
	}
	return *p.Target
}

// InstanceMergePolicy is who may merge in an instance.
type InstanceMergePolicy struct {
	MergePolicy MergePolicy
	Revision    int64
}

// PublicationApproval is the exact change that somebody approved.
type PublicationApproval struct {
	HeadSHA             string
	HeadBranch          string
	BaseRef             string
	PolicyRevision      int64
	PRTitle             string
	PRBody              string
	ContentSHA256       string
	ApprovedByIssuer    string
	ApprovedBySubject   string
	ApprovedByKind      ActingPrincipalKind
	ApprovedAt          time.Time
	CreateDefaultBranch bool
}

// WorkItemPublication is what became of the change of a work item outside.
type WorkItemPublication struct {
	WorkItemID     string
	State          PublicationState
	Approval       *PublicationApproval
	PublishedSHA   string
	Provider       string
	UpstreamRepoID string
	// PRNumber is nil until the pull request is open.
	PRNumber *int64
	PRURL    string
	MergeSHA string
	Detail   string
}

// ApprovalOrEmpty returns the approval, or an empty one without any.
func (p *WorkItemPublication) ApprovalOrEmpty() PublicationApproval {
	if p == nil || p.Approval == nil {
		return PublicationApproval{}
	}
	return *p.Approval
}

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
type PublicationPolicyCheck func(pub *PublicationPolicy, merge *InstanceMergePolicy) error

// PublicationStore stores the policies of instances (what may leave the fort, and
// who may merge) and what was published. A stale revision is refused with
// POLICY_REVISION_STALE (provisioning.Error).
type PublicationStore interface {
	// GetPublicationPolicy returns the default (nothing is published) with
	// revision 0 if none was set.
	GetPublicationPolicy(ctx context.Context, instanceID string) (*PublicationPolicy, error)
	SetPublicationPolicy(ctx context.Context, instanceID string, expected int64, p *PublicationPolicy) (*PublicationPolicy, error)
	// GetMergePolicy returns nil if none was ever set.
	GetMergePolicy(ctx context.Context, instanceID string) (*InstanceMergePolicy, error)
	SetMergePolicy(ctx context.Context, instanceID string, expected int64, p MergePolicy) (*InstanceMergePolicy, error)

	// RevokePublicationConsent ends the consent and stores r with the grant the
	// policy has now, in one transaction. A replay of r.IdempotencyKey changes
	// nothing.
	RevokePublicationConsent(ctx context.Context, r PublicationRevocation) (*PublicationPolicy, error)
	ListPendingRevocations(ctx context.Context) ([]PublicationRevocation, error)
	// SetRevocationTarget fills in what was not known when r was accepted.
	SetRevocationTarget(ctx context.Context, r PublicationRevocation) error
	ConfirmRevocation(ctx context.Context, r PublicationRevocation, at time.Time) error

	// GetItemPublication returns ErrNotFound without one. Its version is for
	// PutItemPublication, which refuses another one with ErrStaleWrite; 0 creates.
	GetItemPublication(ctx context.Context, workItemID string) (*WorkItemPublication, int64, error)
	FindItemPublication(ctx context.Context, provider, upstreamRepoID string, prNumber int64) (*WorkItemPublication, int64, error)
	PutItemPublication(ctx context.Context, p *WorkItemPublication, version int64) error

	// BeginPublicationOperation stores op if check allows it, or returns the
	// stored one with the same action. check runs with the policies locked, so
	// nothing begins once a revocation was accepted.
	BeginPublicationOperation(ctx context.Context, op PublicationOperation, check PublicationPolicyCheck) (stored *PublicationOperation, created bool, err error)
	GetPublicationOperation(ctx context.Context, actionID string) (*PublicationOperation, error)
	UpdatePublicationOperation(ctx context.Context, op PublicationOperation) error
	// ListUnsettledPublicationOperations returns those started or unknown.
	ListUnsettledPublicationOperations(ctx context.Context) ([]PublicationOperation, error)
}
