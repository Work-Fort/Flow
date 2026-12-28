// SPDX-License-Identifier: Apache-2.0
package combine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/wiremap"
)

const workflowActionsPath = "/api/v1/workflow-actions/"

// WorkflowActions implements domain.WorkflowActions with the connection of an
// Adapter.
type WorkflowActions struct{ a *Adapter }

var _ domain.WorkflowActions = WorkflowActions{}

// WorkflowActions returns the workflow actions of the Combine that a calls.
func (a *Adapter) WorkflowActions() domain.WorkflowActions { return WorkflowActions{a: a} }

// post sends one action. An older Combine answers 404 or 405 without a
// ProvisioningError. Every answer that can't be read leaves the outcome open.
func (w WorkflowActions) post(ctx context.Context, action string, req, resp proto.Message) error {
	body, err := wire.Marshal(req)
	if err != nil {
		return fmt.Errorf("encode %s request: %w", action, err)
	}
	path := workflowActionsPath + action
	status, data, err := w.a.send(ctx, http.MethodPost, path, json.RawMessage(body), nil)
	if err != nil {
		return fmt.Errorf("%w: %w", domain.ErrOutcomeUnknown, err)
	}
	if status >= 200 && status < 300 {
		if err := wire.Unmarshal(data, resp); err != nil {
			return fmt.Errorf("%w: decode the answer of combine %s: %w", domain.ErrOutcomeUnknown, action, err)
		}
		return nil
	}
	var refusal commonv1.ProvisioningError
	if wire.Unmarshal(data, &refusal) == nil {
		if e := provisioning.FromProto(&refusal); e != nil {
			if e.Code == commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE {
				return fmt.Errorf("%w: %w", domain.ErrOutcomeUnknown, e)
			}
			return e
		}
	}
	switch {
	case status == http.StatusNotFound, status == http.StatusMethodNotAllowed:
		return fmt.Errorf("%w (HTTP %d for %s)", domain.ErrActionsUnsupported, status, action)
	case status >= 500:
		return fmt.Errorf("%w: combine %s: HTTP %d", domain.ErrOutcomeUnknown, action, status)
	}
	return fmt.Errorf("combine %s: HTTP %d", action, status)
}

// forgeOperation translates op. Its refusal is a *provisioning.Error or nil.
func forgeOperation(op *combinev1.ForgeOperation) domain.ForgeOperation {
	out := domain.ForgeOperation{OperationID: op.GetOperationId(), State: domain.ForgeOperationState(op.GetState())}
	if e := provisioning.FromProto(op.GetError()); e != nil {
		out.Refusal = e
	}
	return out
}

// PublishForkBranch implements domain.WorkflowActions.
func (w WorkflowActions) PublishForkBranch(ctx context.Context, req *domain.PublishForkBranchRequest) (*domain.ForgeOperation, error) {
	resp := &combinev1.PublishForkBranchResponse{}
	if err := w.post(ctx, "publish-branch", wiremap.PublishBranchToProto(req), resp); err != nil {
		return nil, err
	}
	op := forgeOperation(resp.GetOperation())
	return &op, nil
}

// CreateUpstreamPullRequest implements domain.WorkflowActions.
func (w WorkflowActions) CreateUpstreamPullRequest(ctx context.Context, req *domain.UpstreamPullRequestRequest) (*domain.UpstreamPullRequestResult, error) {
	resp := &combinev1.CreateUpstreamPullRequestResponse{}
	if err := w.post(ctx, "upstream-pull-requests", wiremap.CreatePullRequestToProto(req), resp); err != nil {
		return nil, err
	}
	return &domain.UpstreamPullRequestResult{Operation: forgeOperation(resp.GetOperation()), PullRequest: wiremap.PullRequestRefFromProto(resp.GetPullRequest())}, nil
}

// UpdateUpstreamPullRequest implements domain.WorkflowActions.
func (w WorkflowActions) UpdateUpstreamPullRequest(ctx context.Context, req *domain.UpstreamPullRequestRequest) (*domain.ForgeOperation, error) {
	resp := &combinev1.UpdateUpstreamPullRequestResponse{}
	if err := w.post(ctx, "upstream-pull-requests/update", wiremap.UpdatePullRequestToProto(req), resp); err != nil {
		return nil, err
	}
	op := forgeOperation(resp.GetOperation())
	return &op, nil
}

// Merge implements domain.WorkflowActions.
func (w WorkflowActions) Merge(ctx context.Context, req *domain.WorkflowMergeRequest) (*domain.WorkflowMergeResult, error) {
	resp := &combinev1.WorkflowMergeResponse{}
	if err := w.post(ctx, "merge", wiremap.MergeToProto(req), resp); err != nil {
		return nil, err
	}
	return &domain.WorkflowMergeResult{Operation: forgeOperation(resp.GetOperation()), MergeSHA: resp.GetMergeSha(), AlreadyMerged: resp.GetAlreadyMerged()}, nil
}

// RevokePublication implements domain.WorkflowActions.
func (w WorkflowActions) RevokePublication(ctx context.Context, req *domain.RevokePublicationRequest) (domain.ForgeOperationState, error) {
	resp := &combinev1.RevokeForgePublicationResponse{}
	if err := w.post(ctx, "revoke-publication", wiremap.RevokePublicationToProto(req), resp); err != nil {
		return domain.ForgeOperationUnspecified, err
	}
	return domain.ForgeOperationState(resp.GetState()), nil
}

// Operation implements domain.WorkflowActions.
func (w WorkflowActions) Operation(ctx context.Context, wctx domain.WorkflowActionContext, operationID string) (*domain.UpstreamPullRequestResult, error) {
	resp := &combinev1.GetForgeOperationResponse{}
	req := &combinev1.GetForgeOperationRequest{Context: wiremap.ActionContextToProto(wctx), OperationId: operationID}
	if err := w.post(ctx, "operations/"+url.PathEscape(operationID)+"/status", req, resp); err != nil {
		return nil, err
	}
	return &domain.UpstreamPullRequestResult{Operation: forgeOperation(resp.GetOperation()), PullRequest: wiremap.PullRequestRefFromProto(resp.GetPullRequest())}, nil
}

// Repo implements domain.WorkflowActions.
func (w WorkflowActions) Repo(ctx context.Context, name string) (*domain.CombineRepoRef, error) {
	var r combinev1.Repo
	if err := w.a.doJSON(ctx, http.MethodGet, repoPath(name), nil, &r); err != nil {
		return nil, err
	}
	if r.GetId() == "" {
		return nil, errors.New("combine doesn't report the ID of the repository")
	}
	return &domain.CombineRepoRef{ID: r.GetId(), MergePolicyRevision: r.GetMergePolicyRevision()}, nil
}
