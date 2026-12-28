// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PublicationTargetFromProto returns t for the domain, or nil.
func PublicationTargetFromProto(t *flowv1.PublicationTarget) *domain.PublicationTarget {
	if t == nil {
		return nil
	}
	return &domain.PublicationTarget{
		Provider: t.GetProvider(), UpstreamRepoID: t.GetUpstreamRepoId(), ForkRepoID: t.GetForkRepoId(), ForkVerified: t.GetForkVerified(),
		UpstreamBaseRef: t.GetUpstreamBaseRef(), PublishingAccountID: t.GetPublishingAccountId(), PublishingAccountLogin: t.GetPublishingAccountLogin(),
		Visibility: t.GetVisibility(), UpstreamName: t.GetUpstreamName(), ForkName: t.GetForkName(), ForkVisibility: t.GetForkVisibility(),
	}
}

func publicationTargetToProto(t *domain.PublicationTarget) *flowv1.PublicationTarget {
	if t == nil {
		return nil
	}
	return &flowv1.PublicationTarget{
		Provider: t.Provider, UpstreamRepoId: t.UpstreamRepoID, ForkRepoId: t.ForkRepoID, ForkVerified: t.ForkVerified,
		UpstreamBaseRef: t.UpstreamBaseRef, PublishingAccountId: t.PublishingAccountID, PublishingAccountLogin: t.PublishingAccountLogin,
		Visibility: t.Visibility, UpstreamName: t.UpstreamName, ForkName: t.ForkName, ForkVisibility: t.ForkVisibility,
	}
}

// PublicationPolicyToProto returns the wire form of p, or nil.
func PublicationPolicyToProto(p *domain.PublicationPolicy) *flowv1.PublicationPolicy {
	if p == nil {
		return nil
	}
	return &flowv1.PublicationPolicy{
		Revision: p.Revision, ApprovalMode: flowv1.PublicationApprovalMode(p.ApprovalMode), Target: publicationTargetToProto(p.Target),
		PublishGrantId: p.PublishGrantID, PublishGrantRevision: p.PublishGrantRevision,
		ConsentedByIssuer: p.ConsentedByIssuer, ConsentedBySubject: p.ConsentedBySubject, ConsentedAt: timeToProto(p.ConsentedAt),
		ConsentRevokedAt: timeToProto(p.ConsentRevokedAt), RevocationConfirmedAt: timeToProto(p.RevocationConfirmedAt),
	}
}

// PublicationPolicyFromProto is the reverse of PublicationPolicyToProto.
func PublicationPolicyFromProto(p *flowv1.PublicationPolicy) *domain.PublicationPolicy {
	if p == nil {
		return nil
	}
	return &domain.PublicationPolicy{
		Revision: p.GetRevision(), ApprovalMode: domain.PublicationApprovalMode(p.GetApprovalMode()), Target: PublicationTargetFromProto(p.GetTarget()),
		PublishGrantID: p.GetPublishGrantId(), PublishGrantRevision: p.GetPublishGrantRevision(),
		ConsentedByIssuer: p.GetConsentedByIssuer(), ConsentedBySubject: p.GetConsentedBySubject(), ConsentedAt: timeFromProto(p.GetConsentedAt()),
		ConsentRevokedAt: timeFromProto(p.GetConsentRevokedAt()), RevocationConfirmedAt: timeFromProto(p.GetRevocationConfirmedAt()),
	}
}

// InstanceMergePolicyToProto returns the wire form of p, which is empty for nil.
func InstanceMergePolicyToProto(p *domain.InstanceMergePolicy) *flowv1.InstanceMergePolicy {
	if p == nil {
		return &flowv1.InstanceMergePolicy{}
	}
	return &flowv1.InstanceMergePolicy{MergePolicy: commonv1.MergePolicy(p.MergePolicy), Revision: p.Revision}
}

// PublicationApprovalToProto returns the wire form of a, or nil.
func PublicationApprovalToProto(a *domain.PublicationApproval) *flowv1.PublicationApproval {
	if a == nil {
		return nil
	}
	return &flowv1.PublicationApproval{
		HeadSha: a.HeadSHA, HeadBranch: a.HeadBranch, BaseRef: a.BaseRef, PolicyRevision: a.PolicyRevision,
		PrTitle: a.PRTitle, PrBody: a.PRBody, ContentSha256: a.ContentSHA256,
		ApprovedByIssuer: a.ApprovedByIssuer, ApprovedBySubject: a.ApprovedBySubject, ApprovedByKind: commonv1.ActingPrincipalKind(a.ApprovedByKind),
		ApprovedAt: timeToProto(a.ApprovedAt), CreateDefaultBranch: a.CreateDefaultBranch,
	}
}

func publicationApprovalFromProto(a *flowv1.PublicationApproval) *domain.PublicationApproval {
	if a == nil {
		return nil
	}
	return &domain.PublicationApproval{
		HeadSHA: a.GetHeadSha(), HeadBranch: a.GetHeadBranch(), BaseRef: a.GetBaseRef(), PolicyRevision: a.GetPolicyRevision(),
		PRTitle: a.GetPrTitle(), PRBody: a.GetPrBody(), ContentSHA256: a.GetContentSha256(),
		ApprovedByIssuer: a.GetApprovedByIssuer(), ApprovedBySubject: a.GetApprovedBySubject(), ApprovedByKind: domain.ActingPrincipalKind(a.GetApprovedByKind()),
		ApprovedAt: timeFromProto(a.GetApprovedAt()), CreateDefaultBranch: a.GetCreateDefaultBranch(),
	}
}

// WorkItemPublicationToProto returns the wire form of p, or nil.
func WorkItemPublicationToProto(p *domain.WorkItemPublication) *flowv1.WorkItemPublication {
	if p == nil {
		return nil
	}
	return &flowv1.WorkItemPublication{
		WorkItemId: p.WorkItemID, State: flowv1.PublicationState(p.State), Approval: PublicationApprovalToProto(p.Approval),
		PublishedSha: p.PublishedSHA, Provider: p.Provider, UpstreamRepoId: p.UpstreamRepoID, PrNumber: clonePtr(p.PRNumber),
		PrUrl: p.PRURL, MergeSha: p.MergeSHA, Detail: p.Detail,
	}
}

// WorkItemPublicationFromProto is the reverse of WorkItemPublicationToProto.
func WorkItemPublicationFromProto(p *flowv1.WorkItemPublication) *domain.WorkItemPublication {
	if p == nil {
		return nil
	}
	return &domain.WorkItemPublication{
		WorkItemID: p.GetWorkItemId(), State: domain.PublicationState(p.GetState()), Approval: publicationApprovalFromProto(p.GetApproval()),
		PublishedSHA: p.GetPublishedSha(), Provider: p.GetProvider(), UpstreamRepoID: p.GetUpstreamRepoId(), PRNumber: clonePtr(p.PrNumber),
		PRURL: p.GetPrUrl(), MergeSHA: p.GetMergeSha(), Detail: p.GetDetail(),
	}
}
