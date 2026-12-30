// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"bytes"
	"encoding/json"
	"fmt"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// PeerSubmissionFromProto maps the body of a submission.
func PeerSubmissionFromProto(r *flowv1.SubmitPeerIntakeRequest) domain.PeerSubmission {
	s := domain.PeerSubmission{
		HandoffID: r.GetHandoffId(), Kind: domain.PeerIntakeKind(r.GetKind()), Title: r.GetTitle(), Summary: r.GetSummary(),
		Severity: r.GetSeverity(), SourceRef: r.GetSourceRef(),
	}
	if o := r.GetRevisionOffer(); o != nil {
		s.Offer = &domain.PeerRevisionOffer{
			OfferID: o.GetOfferId(), SourceRepoID: o.GetSourceRepoId(), TargetRepoID: o.GetTargetRepoId(),
			BaseSHA: o.GetBaseSha(), HeadSHA: o.GetHeadSha(), BundleSHA256: o.GetBundleSha256(),
		}
	}
	return s
}

// PeerIntakeReceiptToProto is what the peer sees of an intake.
func PeerIntakeReceiptToProto(in *domain.PeerIntake) *flowv1.PeerIntakeReceipt {
	return &flowv1.PeerIntakeReceipt{
		HandoffId: in.Submission.HandoffID, InstanceId: in.InstanceID, Kind: flowv1.PeerIntakeKind(in.Submission.Kind),
		State: flowv1.PeerIntakeState(in.State), PayloadSha256: in.PayloadSHA256, PublicNote: in.PublicNote,
		ReceivedAt: timestamppb.New(in.ReceivedAt), UpdatedAt: timestamppb.New(in.UpdatedAt),
	}
}

// PeerIntakeToProto is what this fort sees of an intake.
func PeerIntakeToProto(in *domain.PeerIntake) *flowv1.PeerIntakeRecord {
	s := in.Submission
	out := &flowv1.PeerIntakeRecord{
		IntakeId: in.ID, InstanceId: in.InstanceID, HandoffId: s.HandoffID, Kind: flowv1.PeerIntakeKind(s.Kind),
		State: flowv1.PeerIntakeState(in.State), SenderPrincipal: in.SenderPrincipal, SourceFortId: in.SourceFortID, TargetFortId: in.TargetFortID,
		Title: s.Title, Summary: s.Summary, Severity: s.Severity, SourceRef: s.SourceRef,
		PayloadSha256: in.PayloadSHA256, PublicNote: in.PublicNote, WorkItemId: in.WorkItemID,
		ReceivedAt: timestamppb.New(in.ReceivedAt), UpdatedAt: timestamppb.New(in.UpdatedAt),
	}
	if o := s.Offer; o != nil {
		out.RevisionOffer = &flowv1.PeerRevisionOffer{
			OfferId: o.OfferID, SourceRepoId: o.SourceRepoID, TargetRepoId: o.TargetRepoID,
			BaseSha: o.BaseSHA, HeadSha: o.HeadSHA, BundleSha256: o.BundleSHA256,
		}
	}
	if b := in.Binding; b != nil {
		out.RevisionBinding = &flowv1.PeerRevisionBinding{
			ImportId: b.ImportID, OfferId: b.OfferID, SourceFortId: b.SourceFortID, SourceRepoId: b.SourceRepoID,
			TargetFortId: b.TargetFortID, TargetRepoId: b.TargetRepoID, PeerPrincipal: b.PeerPrincipal,
			BaseSha: b.BaseSHA, HeadSha: b.HeadSHA, HeadTreeSha: b.HeadTreeSHA, BundleSha256: b.BundleSHA256, QuarantineRef: b.QuarantineRef,
			BoundAt: timestamppb.New(b.BoundAt),
		}
	}
	if !in.DecidedAt.IsZero() {
		out.DecidedBy = &commonv1.ActorRef{Id: in.DecidedBy, Kind: in.DecidedByKind}
		out.DecidedAt = timestamppb.New(in.DecidedAt)
	}
	return out
}

// WorkItemToProto maps a work item as it is stored.
func WorkItemToProto(w *domain.WorkItem) (*flowv1.WorkItem, error) {
	out := &flowv1.WorkItem{
		Id: w.ID, InstanceId: w.InstanceID, Title: w.Title, Description: w.Description, CurrentStepId: w.CurrentStepID,
		AssignedAgentId: w.AssignedAgentID, Priority: string(w.Priority), ApprovedCommit: w.ApprovedCommit, Tags: w.Tags,
		MilestoneId: w.MilestoneID, Bucket: string(w.Bucket), Rank: w.Rank, Horizon: string(w.Horizon),
		CreatedAt: timestamppb.New(w.CreatedAt), UpdatedAt: timestamppb.New(w.UpdatedAt),
	}
	if raw := bytes.TrimSpace(w.Fields); len(raw) > 0 && !bytes.Equal(raw, []byte("{}")) && !bytes.Equal(raw, []byte("null")) {
		var fields map[string]any
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, fmt.Errorf("fields of %s: %w", w.ID, err)
		}
		var err error
		if out.Fields, err = structpb.NewStruct(fields); err != nil {
			return nil, fmt.Errorf("fields of %s: %w", w.ID, err)
		}
	}
	for _, l := range w.ExternalLinks {
		out.ExternalLinks = append(out.ExternalLinks, &flowv1.WorkItemExternalLink{
			Id: l.ID, WorkItemId: l.WorkItemID, ServiceType: l.ServiceType, Adapter: l.Adapter, ExternalId: l.ExternalID, Url: l.URL,
		})
	}
	return out, nil
}
