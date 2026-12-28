// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"

	"github.com/Work-Fort/Flow/internal/domain"
)

// CeremonyBindingToProto returns the wire form of b.
func CeremonyBindingToProto(b *domain.CeremonyBinding) *flowv1.CeremonyBinding {
	return &flowv1.CeremonyBinding{
		FortId: b.FortID, RequestId: b.RequestID,
		CeremonyOriginId: b.CeremonyOriginID, CeremonyRegistrationRevision: b.CeremonyRegistrationRevision,
		DeliveryServiceId: b.DeliveryServiceID, TargetNodeId: b.TargetNodeID, RecipientId: b.RecipientID,
		RecipientKeyFingerprint: b.RecipientKeyFingerprint, Action: b.Action, SourceRevisionDigest: b.SourceRevisionDigest,
		OperatorIssuer: b.OperatorIssuer, OperatorSubject: b.OperatorSubject, ExpiresAt: timeToProto(b.ExpiresAt),
		LinkedWorkItemId: b.LinkedWorkItemID, LinkedGateStepId: b.LinkedGateStepID, LinkedGateRevision: b.LinkedGateRevision,
	}
}

// CeremonyBindingFromProto is the reverse of CeremonyBindingToProto.
func CeremonyBindingFromProto(b *flowv1.CeremonyBinding) domain.CeremonyBinding {
	return domain.CeremonyBinding{
		FortID: b.GetFortId(), RequestID: b.GetRequestId(),
		CeremonyOriginID: b.GetCeremonyOriginId(), CeremonyRegistrationRevision: b.GetCeremonyRegistrationRevision(),
		DeliveryServiceID: b.GetDeliveryServiceId(), TargetNodeID: b.GetTargetNodeId(), RecipientID: b.GetRecipientId(),
		RecipientKeyFingerprint: b.GetRecipientKeyFingerprint(), Action: b.GetAction(), SourceRevisionDigest: b.GetSourceRevisionDigest(),
		OperatorIssuer: b.GetOperatorIssuer(), OperatorSubject: b.GetOperatorSubject(), ExpiresAt: timeFromProto(b.GetExpiresAt()),
		LinkedWorkItemID: b.GetLinkedWorkItemId(), LinkedGateStepID: b.GetLinkedGateStepId(), LinkedGateRevision: b.GetLinkedGateRevision(),
	}
}

// CeremonyToProto returns the wire form of r, or nil.
func CeremonyToProto(r *domain.CeremonyRequest) *flowv1.CeremonyRequest {
	if r == nil {
		return nil
	}
	q := r.Requester
	out := &flowv1.CeremonyRequest{
		Binding: CeremonyBindingToProto(&r.Binding), SubjectDigest: r.SubjectDigest,
		State: flowv1.CeremonyState(r.State), ErrorCode: flowv1.CeremonyErrorCode(r.ErrorCode),
		CreatedAt: timeToProto(r.CreatedAt), UpdatedAt: timeToProto(r.UpdatedAt),
	}
	if q != (domain.CeremonyRequester{}) {
		out.Requester = &commonv1.ActorRef{Id: q.ID, Username: q.Username, Kind: q.Kind, Subject: q.Subject}
		if q.Issuer != "" {
			out.Requester.Issuer = &q.Issuer
		}
	}
	if h := r.Handoff; h != nil {
		out.Handoff = &flowv1.CeremonyHandoff{TransactionId: h.TransactionID, CeremonyOriginId: h.CeremonyOriginID,
			CeremonyRegistrationRevision: h.CeremonyRegistrationRevision}
	}
	if c := r.Claim; c != nil {
		out.Claim = &flowv1.CeremonyClaim{ClaimId: c.ClaimID, ClaimedAt: timeToProto(c.ClaimedAt)}
	}
	if c := r.Receipt; c != nil {
		out.Receipt = &flowv1.CeremonyReceipt{RequestId: c.RequestID, ClaimId: c.ClaimID, SubjectDigest: c.SubjectDigest,
			Outcome: flowv1.CeremonyState(c.Outcome), ErrorCode: flowv1.CeremonyErrorCode(c.ErrorCode), RecipientId: c.RecipientID,
			InstalledRevision: c.InstalledRevision, RecordedAt: timeToProto(c.RecordedAt)}
	}
	return out
}

// CeremonyFromProto is the reverse of CeremonyToProto.
func CeremonyFromProto(r *flowv1.CeremonyRequest) *domain.CeremonyRequest {
	if r == nil {
		return nil
	}
	q := r.GetRequester()
	out := &domain.CeremonyRequest{
		Binding: CeremonyBindingFromProto(r.GetBinding()), SubjectDigest: r.GetSubjectDigest(),
		State: domain.CeremonyState(r.GetState()), ErrorCode: domain.CeremonyErrorCode(r.GetErrorCode()),
		Requester: domain.CeremonyRequester{ID: q.GetId(), Username: q.GetUsername(), Kind: q.GetKind(), Subject: q.GetSubject(), Issuer: q.GetIssuer()},
		CreatedAt: timeFromProto(r.GetCreatedAt()), UpdatedAt: timeFromProto(r.GetUpdatedAt()),
	}
	if h := r.GetHandoff(); h != nil {
		out.Handoff = &domain.CeremonyHandoff{TransactionID: h.GetTransactionId(), CeremonyOriginID: h.GetCeremonyOriginId(),
			CeremonyRegistrationRevision: h.GetCeremonyRegistrationRevision()}
	}
	if c := r.GetClaim(); c != nil {
		out.Claim = &domain.CeremonyClaim{ClaimID: c.GetClaimId(), ClaimedAt: timeFromProto(c.GetClaimedAt())}
	}
	if c := r.GetReceipt(); c != nil {
		out.Receipt = &domain.CeremonyReceipt{RequestID: c.GetRequestId(), ClaimID: c.GetClaimId(), SubjectDigest: c.GetSubjectDigest(),
			Outcome: domain.CeremonyState(c.GetOutcome()), ErrorCode: domain.CeremonyErrorCode(c.GetErrorCode()), RecipientID: c.GetRecipientId(),
			InstalledRevision: c.GetInstalledRevision(), RecordedAt: timeFromProto(c.GetRecordedAt())}
	}
	return out
}
