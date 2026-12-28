// SPDX-License-Identifier: Apache-2.0
package wiremap

import (
	"math/rand/v2"
	"testing"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/Work-Fort/Flow/internal/domain"
)

// fill sets every field of m, so that a field that a mapping forgets shows.
func fill(m protoreflect.Message) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		f := fields.Get(i)
		switch f.Kind() {
		case protoreflect.MessageKind:
			sub := m.NewField(f)
			if f.Message().FullName() == "google.protobuf.Timestamp" {
				sub.Message().Set(f.Message().Fields().ByName("seconds"), protoreflect.ValueOfInt64(1_800_000_000+rand.Int64N(1000)))
			} else {
				fill(sub.Message())
			}
			m.Set(f, sub)
		case protoreflect.StringKind:
			m.Set(f, protoreflect.ValueOfString(string(f.Name())+"-value"))
		case protoreflect.BoolKind:
			m.Set(f, protoreflect.ValueOfBool(true))
		case protoreflect.Int64Kind:
			m.Set(f, protoreflect.ValueOfInt64(1+rand.Int64N(1000)))
		case protoreflect.EnumKind:
			m.Set(f, protoreflect.ValueOfEnum(protoreflect.EnumNumber(1+rand.IntN(f.Enum().Values().Len()-1))))
		default:
			panic("fill doesn't know " + f.Kind().String())
		}
	}
}

func filled[M proto.Message](m M) M {
	fill(m.ProtoReflect())
	return m
}

// TestRoundTrips checks that no field gets lost: the store writes what the
// mappings return.
func TestRoundTrips(t *testing.T) {
	push := filled(&combinev1.PublishForkBranchRequest{})
	push.ExpectedRemoteSha = nil // Flow never sets it
	cer, policy := filled(&flowv1.CeremonyRequest{}), filled(&flowv1.PublicationPolicy{})
	item, open := filled(&flowv1.WorkItemPublication{}), filled(&combinev1.CreateUpstreamPullRequestRequest{})
	for _, c := range []struct{ in, out proto.Message }{
		{cer, CeremonyToProto(CeremonyFromProto(cer).Clone())},
		{policy, PublicationPolicyToProto(PublicationPolicyFromProto(policy))},
		{item, WorkItemPublicationToProto(WorkItemPublicationFromProto(item))},
		{open, CreatePullRequestToProto(CreatePullRequestFromProto(open))},
		{push, PublishBranchToProto(PublishBranchFromProto(push))},
		// Empty ones stay empty.
		{&flowv1.PublicationPolicy{}, PublicationPolicyToProto(PublicationPolicyFromProto(&flowv1.PublicationPolicy{}))},
		{&flowv1.WorkItemPublication{}, WorkItemPublicationToProto(WorkItemPublicationFromProto(&flowv1.WorkItemPublication{}))},
	} {
		if !proto.Equal(c.in, c.out) {
			t.Errorf("%s:\n in %v\nout %v", c.in.ProtoReflect().Descriptor().Name(), c.in, c.out)
		}
	}
}

// TestEnums checks that the numbers of the domain are those of the wire. A value
// that Proto adds has to be added to the domain too.
func TestEnums(t *testing.T) {
	for _, c := range []struct {
		e    protoreflect.Enum
		last int32 // the highest number that the domain knows
	}{
		{flowv1.CeremonyState(0), int32(domain.CeremonyStateUnknownOutcome)},
		{flowv1.CeremonyErrorCode(0), int32(domain.CeremonyErrorUnknownOutcome)},
		{flowv1.PublicationApprovalMode(0), int32(domain.PublicationApprovalLeadReviewed)},
		{flowv1.PublicationState(0), int32(domain.PublicationStateUnknownOutcome)},
		{commonv1.MergePolicy(0), int32(domain.MergePolicyUpstreamOnly)},
		{commonv1.ActingPrincipalKind(0), int32(domain.ActingPrincipalAgent)},
		{commonv1.FlowActivityBucket(0), int32(domain.ActivityBucketOverHundred)},
		{commonv1.ProvisioningStepState(0), int32(domain.ForgeOperationWaitingForUser)},
	} {
		if n := c.e.Descriptor().Values().Len(); n != int(c.last)+1 {
			t.Errorf("%s has %d values, the domain %d", c.e.Descriptor().Name(), n, c.last+1)
		}
	}
	name := func(n interface{ String() string }) string { return n.String() }
	for got, want := range map[string]string{
		name(flowv1.CeremonyState(domain.CeremonyStatePending)):        "CEREMONY_STATE_PENDING",
		name(flowv1.CeremonyState(domain.CeremonyStateInProgress)):     "CEREMONY_STATE_IN_PROGRESS",
		name(flowv1.CeremonyState(domain.CeremonyStateReady)):          "CEREMONY_STATE_READY",
		name(flowv1.CeremonyState(domain.CeremonyStateFailed)):         "CEREMONY_STATE_FAILED",
		name(flowv1.CeremonyState(domain.CeremonyStateExpired)):        "CEREMONY_STATE_EXPIRED",
		name(flowv1.CeremonyState(domain.CeremonyStateCancelled)):      "CEREMONY_STATE_CANCELLED",
		name(flowv1.CeremonyState(domain.CeremonyStateUnknownOutcome)): "CEREMONY_STATE_UNKNOWN_OUTCOME",

		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorPRFUnsupported)):       "CEREMONY_ERROR_CODE_PRF_UNSUPPORTED",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorCancelled)):            "CEREMONY_ERROR_CODE_CANCELLED",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorWrongKey)):             "CEREMONY_ERROR_CODE_WRONG_KEY",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorExpired)):              "CEREMONY_ERROR_CODE_EXPIRED",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorBindingMismatch)):      "CEREMONY_ERROR_CODE_BINDING_MISMATCH",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorOriginMismatch)):       "CEREMONY_ERROR_CODE_ORIGIN_MISMATCH",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorReplayRejected)):       "CEREMONY_ERROR_CODE_REPLAY_REJECTED",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorRecipientUnready)):     "CEREMONY_ERROR_CODE_RECIPIENT_UNREADY",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorClaimConflict)):        "CEREMONY_ERROR_CODE_CLAIM_CONFLICT",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorStaleRegistration)):    "CEREMONY_ERROR_CODE_STALE_REGISTRATION",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorUnauthorizedService)):  "CEREMONY_ERROR_CODE_UNAUTHORIZED_SERVICE",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorUnauthorizedOperator)): "CEREMONY_ERROR_CODE_UNAUTHORIZED_OPERATOR",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorDeliveryFailed)):       "CEREMONY_ERROR_CODE_DELIVERY_FAILED",
		name(flowv1.CeremonyErrorCode(domain.CeremonyErrorUnknownOutcome)):       "CEREMONY_ERROR_CODE_UNKNOWN_OUTCOME",

		name(commonv1.FlowActivityBucket(domain.ActivityBucketZero)):               "FLOW_ACTIVITY_BUCKET_ZERO",
		name(commonv1.FlowActivityBucket(domain.ActivityBucketOneToFive)):          "FLOW_ACTIVITY_BUCKET_ONE_TO_FIVE",
		name(commonv1.FlowActivityBucket(domain.ActivityBucketSixToTwenty)):        "FLOW_ACTIVITY_BUCKET_SIX_TO_TWENTY",
		name(commonv1.FlowActivityBucket(domain.ActivityBucketTwentyOneToHundred)): "FLOW_ACTIVITY_BUCKET_TWENTY_ONE_TO_HUNDRED",
		name(commonv1.FlowActivityBucket(domain.ActivityBucketOverHundred)):        "FLOW_ACTIVITY_BUCKET_ONE_HUNDRED_ONE_PLUS",

		name(flowv1.PublicationApprovalMode(domain.PublicationApprovalHumanEachChange)): "PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE",
		name(flowv1.PublicationApprovalMode(domain.PublicationApprovalLeadReviewed)):    "PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED",

		name(flowv1.PublicationState(domain.PublicationStateWaitingForApproval)):         "PUBLICATION_STATE_WAITING_FOR_APPROVAL",
		name(flowv1.PublicationState(domain.PublicationStateApproved)):                   "PUBLICATION_STATE_APPROVED",
		name(flowv1.PublicationState(domain.PublicationStateBranchPublishedPRNotOpened)): "PUBLICATION_STATE_BRANCH_PUBLISHED_PR_NOT_OPENED",
		name(flowv1.PublicationState(domain.PublicationStatePROpen)):                     "PUBLICATION_STATE_PR_OPEN",
		name(flowv1.PublicationState(domain.PublicationStateMerged)):                     "PUBLICATION_STATE_MERGED",
		name(flowv1.PublicationState(domain.PublicationStateClosed)):                     "PUBLICATION_STATE_CLOSED",
		name(flowv1.PublicationState(domain.PublicationStateUnknownOutcome)):             "PUBLICATION_STATE_UNKNOWN_OUTCOME",

		name(commonv1.MergePolicy(domain.MergePolicyLeadApproves)): "MERGE_POLICY_LEAD_APPROVES",
		name(commonv1.MergePolicy(domain.MergePolicyHumanOnly)):    "MERGE_POLICY_HUMAN_ONLY",
		name(commonv1.MergePolicy(domain.MergePolicyUpstreamOnly)): "MERGE_POLICY_UPSTREAM_ONLY",

		name(commonv1.ActingPrincipalKind(domain.ActingPrincipalHuman)): "ACTING_PRINCIPAL_KIND_HUMAN",
		name(commonv1.ActingPrincipalKind(domain.ActingPrincipalAgent)): "ACTING_PRINCIPAL_KIND_AGENT",

		name(commonv1.ProvisioningStepState(domain.ForgeOperationPending)):         "PROVISIONING_STEP_STATE_PENDING",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationRunning)):         "PROVISIONING_STEP_STATE_RUNNING",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationSucceeded)):       "PROVISIONING_STEP_STATE_SUCCEEDED",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationFailedRetryable)): "PROVISIONING_STEP_STATE_FAILED_RETRYABLE",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationFailedPermanent)): "PROVISIONING_STEP_STATE_FAILED_PERMANENT",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationUnknownOutcome)):  "PROVISIONING_STEP_STATE_UNKNOWN_OUTCOME",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationCancelled)):       "PROVISIONING_STEP_STATE_CANCELLED",
		name(commonv1.ProvisioningStepState(domain.ForgeOperationWaitingForUser)):  "PROVISIONING_STEP_STATE_WAITING_FOR_USER",
	} {
		if got != want {
			t.Errorf("%s has the number of %s", want, got)
		}
	}
}
