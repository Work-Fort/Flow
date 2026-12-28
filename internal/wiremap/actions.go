// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// ActionContextToProto returns the wire form of c.
func ActionContextToProto(c domain.WorkflowActionContext) *commonv1.WorkflowActionContext {
	return &commonv1.WorkflowActionContext{
		ActorIssuer: c.ActorIssuer, ActorSubject: c.ActorSubject, ActorKind: commonv1.ActingPrincipalKind(c.ActorKind),
		TeamId: c.TeamID, InstanceId: c.InstanceID, WorkItemId: c.WorkItemID, ActionId: c.ActionID, PolicyRevision: c.PolicyRevision,
		Target: &commonv1.WorkflowActionTarget{Provider: c.Target.Provider, RepoId: c.Target.RepoID, PrNumber: clonePtr(c.Target.PRNumber),
			BaseRef: c.Target.BaseRef, ExpectedHeadSha: c.Target.ExpectedHeadSHA},
	}
}

// ActionContextFromProto is the reverse of ActionContextToProto.
func ActionContextFromProto(c *commonv1.WorkflowActionContext) domain.WorkflowActionContext {
	t := c.GetTarget()
	out := domain.WorkflowActionContext{
		ActorIssuer: c.GetActorIssuer(), ActorSubject: c.GetActorSubject(), ActorKind: domain.ActingPrincipalKind(c.GetActorKind()),
		TeamID: c.GetTeamId(), InstanceID: c.GetInstanceId(), WorkItemID: c.GetWorkItemId(), ActionID: c.GetActionId(), PolicyRevision: c.GetPolicyRevision(),
		Target: domain.WorkflowActionTarget{Provider: t.GetProvider(), RepoID: t.GetRepoId(), BaseRef: t.GetBaseRef(), ExpectedHeadSHA: t.GetExpectedHeadSha()},
	}
	if t != nil {
		out.Target.PRNumber = clonePtr(t.PrNumber)
	}
	return out
}

// PublishBranchToProto returns the wire form of r.
func PublishBranchToProto(r *domain.PublishForkBranchRequest) *combinev1.PublishForkBranchRequest {
	return &combinev1.PublishForkBranchRequest{Context: ActionContextToProto(r.Context), IdempotencyKey: r.IdempotencyKey, RepoId: r.RepoID,
		SourceBranch: r.SourceBranch, PublishGrantId: r.PublishGrantID, ExpectedGrantRevision: r.ExpectedGrantRevision, CreateDefaultBranch: r.CreateDefaultBranch}
}

// PublishBranchFromProto is the reverse of PublishBranchToProto.
func PublishBranchFromProto(r *combinev1.PublishForkBranchRequest) *domain.PublishForkBranchRequest {
	return &domain.PublishForkBranchRequest{Context: ActionContextFromProto(r.GetContext()), IdempotencyKey: r.GetIdempotencyKey(), RepoID: r.GetRepoId(),
		SourceBranch: r.GetSourceBranch(), PublishGrantID: r.GetPublishGrantId(), ExpectedGrantRevision: r.GetExpectedGrantRevision(), CreateDefaultBranch: r.GetCreateDefaultBranch()}
}

func contentToProto(c domain.UpstreamPullRequestContent) *combinev1.UpstreamPullRequestContent {
	return &combinev1.UpstreamPullRequestContent{Title: c.Title, Body: c.Body, ContentSha256: c.ContentSHA256}
}

// CreatePullRequestToProto returns the wire form of r for a new pull request.
func CreatePullRequestToProto(r *domain.UpstreamPullRequestRequest) *combinev1.CreateUpstreamPullRequestRequest {
	return &combinev1.CreateUpstreamPullRequestRequest{Context: ActionContextToProto(r.Context), IdempotencyKey: r.IdempotencyKey, RepoId: r.RepoID,
		HeadRepoId: r.HeadRepoID, HeadBranch: r.HeadBranch, PublishGrantId: r.PublishGrantID, ExpectedGrantRevision: r.ExpectedGrantRevision,
		Content: contentToProto(r.Content)}
}

// CreatePullRequestFromProto is the reverse of CreatePullRequestToProto.
func CreatePullRequestFromProto(r *combinev1.CreateUpstreamPullRequestRequest) *domain.UpstreamPullRequestRequest {
	c := r.GetContent()
	return &domain.UpstreamPullRequestRequest{Context: ActionContextFromProto(r.GetContext()), IdempotencyKey: r.GetIdempotencyKey(), RepoID: r.GetRepoId(),
		HeadRepoID: r.GetHeadRepoId(), HeadBranch: r.GetHeadBranch(), PublishGrantID: r.GetPublishGrantId(), ExpectedGrantRevision: r.GetExpectedGrantRevision(),
		Content: domain.UpstreamPullRequestContent{Title: c.GetTitle(), Body: c.GetBody(), ContentSHA256: c.GetContentSha256()}}
}

// UpdatePullRequestToProto returns the wire form of r for an open pull request.
func UpdatePullRequestToProto(r *domain.UpstreamPullRequestRequest) *combinev1.UpdateUpstreamPullRequestRequest {
	return &combinev1.UpdateUpstreamPullRequestRequest{Context: ActionContextToProto(r.Context), IdempotencyKey: r.IdempotencyKey, RepoId: r.RepoID,
		PublishGrantId: r.PublishGrantID, ExpectedGrantRevision: r.ExpectedGrantRevision, Content: contentToProto(r.Content)}
}

// MergeToProto returns the wire form of r.
func MergeToProto(r *domain.WorkflowMergeRequest) *combinev1.WorkflowMergeRequest {
	return &combinev1.WorkflowMergeRequest{Context: ActionContextToProto(r.Context), IdempotencyKey: r.IdempotencyKey, RepoId: r.RepoID,
		MergeMethod: r.MergeMethod, CommitTitle: r.CommitTitle, ForgeGrantId: r.ForgeGrantID, ExpectedGrantRevision: r.ExpectedGrantRevision}
}

// RevokePublicationToProto returns the wire form of r.
func RevokePublicationToProto(r *domain.RevokePublicationRequest) *combinev1.RevokeForgePublicationRequest {
	return &combinev1.RevokeForgePublicationRequest{ActorIssuer: r.ActorIssuer, ActorSubject: r.ActorSubject, TeamId: r.TeamID, InstanceId: r.InstanceID,
		IdempotencyKey: r.IdempotencyKey, RepoId: r.RepoID, ForgeGrantId: r.ForgeGrantID}
}

// PullRequestRefFromProto returns r for the domain, or nil.
func PullRequestRefFromProto(r *combinev1.UpstreamPullRequestRef) *domain.UpstreamPullRequestRef {
	if r == nil {
		return nil
	}
	return &domain.UpstreamPullRequestRef{PRNumber: r.GetPrNumber(), URL: r.GetUrl()}
}
