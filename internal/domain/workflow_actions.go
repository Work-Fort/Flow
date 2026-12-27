// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"errors"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
)

var (
	// ErrActionsUnsupported means that Combine is too old for the workflow
	// actions. There is no other route to fall back to.
	ErrActionsUnsupported = errors.New("combine doesn't support workflow actions")
	// ErrOutcomeUnknown means that no usable answer came back, so the call may
	// have taken effect. Ask again with the same key.
	ErrOutcomeUnknown = errors.New("the outcome is not known")
)

// WorkflowActions are Combine's calls for publishing and merging on behalf of
// whoever acts. Refusals are *provisioning.Error.
type WorkflowActions interface {
	PublishForkBranch(ctx context.Context, req *combinev1.PublishForkBranchRequest) (*combinev1.PublishForkBranchResponse, error)
	CreateUpstreamPullRequest(ctx context.Context, req *combinev1.CreateUpstreamPullRequestRequest) (*combinev1.CreateUpstreamPullRequestResponse, error)
	UpdateUpstreamPullRequest(ctx context.Context, req *combinev1.UpdateUpstreamPullRequestRequest) (*combinev1.UpdateUpstreamPullRequestResponse, error)
	Merge(ctx context.Context, req *combinev1.WorkflowMergeRequest) (*combinev1.WorkflowMergeResponse, error)
	RevokePublication(ctx context.Context, req *combinev1.RevokeForgePublicationRequest) (*combinev1.RevokeForgePublicationResponse, error)
	Operation(ctx context.Context, req *combinev1.GetForgeOperationRequest) (*combinev1.GetForgeOperationResponse, error)
	// Repo reads a repository by name, with its immutable ID and the revision of
	// its merge policy.
	Repo(ctx context.Context, name string) (*combinev1.Repo, error)
}
