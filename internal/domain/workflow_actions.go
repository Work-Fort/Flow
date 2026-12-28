// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"
)

var (
	// ErrActionsUnsupported means that Combine is too old for the workflow
	// actions. There is no other route to fall back to.
	ErrActionsUnsupported = errors.New("combine doesn't support workflow actions")
	// ErrOutcomeUnknown means that no usable answer came back, so the call may
	// have taken effect. Ask again with the same key.
	ErrOutcomeUnknown = errors.New("the outcome is not known")
)

// ActingPrincipalKind is what kind of principal acts. The numbers are those of
// workfort.common.v1.ActingPrincipalKind.
type ActingPrincipalKind int32

// Kinds of an acting principal.
const (
	ActingPrincipalUnspecified ActingPrincipalKind = iota
	ActingPrincipalHuman
	ActingPrincipalAgent
)

// ForgeOperationState is how far an operation of Combine got. The numbers are
// those of workfort.common.v1.ProvisioningStepState.
type ForgeOperationState int32

// States of a ForgeOperation.
const (
	ForgeOperationUnspecified ForgeOperationState = iota
	ForgeOperationPending
	ForgeOperationRunning
	ForgeOperationSucceeded
	ForgeOperationFailedRetryable
	ForgeOperationFailedPermanent
	ForgeOperationUnknownOutcome
	ForgeOperationCancelled
	ForgeOperationWaitingForUser
)

// WorkflowActionTarget is the exact thing that an action changes.
type WorkflowActionTarget struct {
	Provider        string
	RepoID          string
	PRNumber        *int64
	BaseRef         string
	ExpectedHeadSHA string
}

// WorkflowActionContext says who acts, for which work item and under which
// revision of the policy.
type WorkflowActionContext struct {
	ActorIssuer    string
	ActorSubject   string
	ActorKind      ActingPrincipalKind
	TeamID         string
	InstanceID     string
	WorkItemID     string
	ActionID       string
	Target         WorkflowActionTarget
	PolicyRevision int64
}

// ForgeOperation is Combine's record of an action.
type ForgeOperation struct {
	OperationID string
	State       ForgeOperationState
	// Refusal is why it failed (*provisioning.Error), or nil.
	Refusal error
}

// UpstreamPullRequestContent is the text of a pull request, with its hash.
type UpstreamPullRequestContent struct {
	Title         string
	Body          string
	ContentSHA256 string
}

// UpstreamPullRequestRef names a pull request on the forge.
type UpstreamPullRequestRef struct {
	PRNumber int64
	URL      string
}

// PublishForkBranchRequest pushes the approved commit.
type PublishForkBranchRequest struct {
	Context               WorkflowActionContext
	IdempotencyKey        string
	RepoID                string
	SourceBranch          string
	PublishGrantID        string
	ExpectedGrantRevision int64
	CreateDefaultBranch   bool
}

// UpstreamPullRequestRequest opens the pull request of a pushed branch, or
// changes the text of an open one. Only the first has a head.
type UpstreamPullRequestRequest struct {
	Context               WorkflowActionContext
	IdempotencyKey        string
	RepoID                string
	HeadRepoID            string
	HeadBranch            string
	PublishGrantID        string
	ExpectedGrantRevision int64
	Content               UpstreamPullRequestContent
}

// UpstreamPullRequestResult answers an UpstreamPullRequestRequest.
type UpstreamPullRequestResult struct {
	Operation ForgeOperation
	// PullRequest is nil if the answer names none.
	PullRequest *UpstreamPullRequestRef
}

// WorkflowMergeRequest merges a pull request.
type WorkflowMergeRequest struct {
	Context               WorkflowActionContext
	IdempotencyKey        string
	RepoID                string
	MergeMethod           string
	CommitTitle           string
	ForgeGrantID          string
	ExpectedGrantRevision int64
}

// WorkflowMergeResult answers a WorkflowMergeRequest.
type WorkflowMergeResult struct {
	Operation     ForgeOperation
	MergeSHA      string
	AlreadyMerged bool
}

// RevokePublicationRequest takes the rights from a grant.
type RevokePublicationRequest struct {
	ActorIssuer    string
	ActorSubject   string
	TeamID         string
	InstanceID     string
	IdempotencyKey string
	RepoID         string
	ForgeGrantID   string
}

// CombineRepoRef is a repository by its immutable ID.
type CombineRepoRef struct {
	ID                  string
	MergePolicyRevision int64
}

// WorkflowActions are Combine's calls for publishing and merging on behalf of
// whoever acts. Refusals are *provisioning.Error.
type WorkflowActions interface {
	PublishForkBranch(ctx context.Context, req *PublishForkBranchRequest) (*ForgeOperation, error)
	CreateUpstreamPullRequest(ctx context.Context, req *UpstreamPullRequestRequest) (*UpstreamPullRequestResult, error)
	UpdateUpstreamPullRequest(ctx context.Context, req *UpstreamPullRequestRequest) (*ForgeOperation, error)
	Merge(ctx context.Context, req *WorkflowMergeRequest) (*WorkflowMergeResult, error)
	RevokePublication(ctx context.Context, req *RevokePublicationRequest) (ForgeOperationState, error)
	// Operation asks what became of an operation. The answer names the pull
	// request if it opened one.
	Operation(ctx context.Context, wctx WorkflowActionContext, operationID string) (*UpstreamPullRequestResult, error)
	// Repo reads a repository by name, with its immutable ID and the revision of
	// its merge policy.
	Repo(ctx context.Context, name string) (*CombineRepoRef, error)
}
