// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// protoJSON keeps a message as ProtoJSON in a record.
type protoJSON[M proto.Message] struct{ m M }

func (p protoJSON[M]) MarshalJSON() ([]byte, error) { return wire.Marshal(p.m) }

func (p *protoJSON[M]) UnmarshalJSON(b []byte) error {
	p.m = p.m.ProtoReflect().New().Interface().(M)
	return wire.Unmarshal(b, p.m)
}

// record is the state of a run. It is written as a whole, so everything in it
// changes in one transaction.
type record struct {
	Run     protoJSON[*flowv1.ProjectProvisioningRun] `json:"run"`
	Choices protoJSON[*flowv1.ProjectChoices]         `json:"choices"`
	Steps   map[string]*stepRecord                    `json:"steps"`
	// Requests are the retries, cancels and confirmations so far, by kind, step
	// and key.
	Requests      map[string]*requestRecord      `json:"requests,omitempty"`
	Confirmations map[string]*confirmationRecord `json:"confirmations,omitempty"`
	// NoAuthority is set while the run waits because the person may not go on now.
	NoAuthority bool `json:"no_authority,omitempty"`
}

// stepRecord is what the engine knows about a step besides its public part.
type stepRecord struct {
	// Key is the idempotency key of the current input and Hash the fingerprint of
	// the request that was sent with it. Generation counts the inputs.
	Key        string `json:"key"`
	Hash       string `json:"hash,omitempty"`
	Generation int    `json:"generation"`
	// Digest is the audience that the person confirmed.
	Digest   string                 `json:"digest,omitempty"`
	Audience commonv1.AudienceScope `json:"audience,omitempty"`
	Members  []string               `json:"members,omitempty"`
	// ImportRef replaces the one of the choices.
	ImportRef string `json:"import_ref,omitempty"`
	// Operation is the import of the current input. ResumeKey is set while a
	// confirmed resume of it has no answer yet.
	Operation string `json:"operation,omitempty"`
	ResumeKey string `json:"resume_key,omitempty"`
	// Tries counts automatic tries since the last progress, and NextAt is when
	// the next one is due.
	Tries  int       `json:"tries,omitempty"`
	NextAt time.Time `json:"next_at,omitzero"`
	// Cleaned is set once the cleanup of the step is decided.
	Cleaned bool `json:"cleaned,omitempty"`
	// Removed is set if cleanup removed the resource.
	Removed bool `json:"removed,omitempty"`
	// Grant is what the board needs of the forge grant, once Combine bound it to
	// the repository.
	Grant *grantRecord `json:"grant,omitempty"`
	// Outside is what the step made on another forge.
	Outside []protoJSON[*commonv1.RetainedResource] `json:"outside,omitempty"`
}

// grantRecord is a bound forge grant. It is not a credential.
type grantRecord struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	// Upstream is the OWNER/REPO that pull requests go to.
	Upstream string `json:"upstream,omitempty"`
	// What Combine verified about the repository that the grant is bound to.
	Provider     string `json:"provider,omitempty"`
	RepoID       string `json:"repo_id,omitempty"`
	Visibility   string `json:"visibility,omitempty"`
	AccountID    string `json:"account_id,omitempty"`
	AccountLogin string `json:"account_login,omitempty"`
}

type requestRecord struct {
	Hash string `json:"hash"`
	// Confirmation is the ID of the one that a refresh made.
	Confirmation string `json:"confirmation,omitempty"`
}

type confirmationRecord struct {
	Confirmation protoJSON[*flowv1.ProjectStepConfirmation] `json:"confirmation"`
	Used         bool                                       `json:"used,omitempty"`
}

func decodeRecord(r *domain.ProvisioningRun) (*record, error) {
	var rec record
	if err := json.Unmarshal([]byte(r.Record), &rec); err != nil {
		return nil, fmt.Errorf("decode provisioning run %s: %w", r.ID, err)
	}
	if rec.Requests == nil {
		rec.Requests = map[string]*requestRecord{}
	}
	if rec.Confirmations == nil {
		rec.Confirmations = map[string]*confirmationRecord{}
	}
	return &rec, nil
}

func (rec *record) encode() (string, error) {
	b, err := json.Marshal(rec)
	return string(b), err
}

func (rec *record) step(id string) (*flowv1.ProjectProvisioningStep, *stepRecord) {
	for _, s := range rec.Run.m.GetSteps() {
		if s.GetStepId() == id {
			return s, rec.Steps[id]
		}
	}
	return nil, nil
}

// changedSince returns the steps that differ from before.
func (rec *record) changedSince(before *flowv1.ProjectProvisioningRun) []*flowv1.ProjectProvisioningStep {
	var out []*flowv1.ProjectProvisioningStep
	for _, s := range rec.Run.m.GetSteps() {
		if !slices.ContainsFunc(before.GetSteps(), func(b *flowv1.ProjectProvisioningStep) bool { return proto.Equal(b, s) }) {
			out = append(out, s)
		}
	}
	return out
}

// Short names for the states.
const (
	stepPending   = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_PENDING
	stepRunning   = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_RUNNING
	stepSucceeded = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED
	stepRetryable = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_RETRYABLE
	stepPermanent = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_PERMANENT
	stepUnknown   = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_UNKNOWN_OUTCOME
	stepCancelled = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_CANCELLED
	stepWaiting   = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_WAITING_FOR_USER

	runPending         = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_PENDING
	runRunning         = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_RUNNING
	runWaiting         = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_WAITING_FOR_USER
	runPartial         = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_PARTIAL
	runCancelRequested = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_CANCEL_REQUESTED
	runSucceeded       = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_SUCCEEDED
	runFailed          = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_FAILED
	runCancelled       = commonv1.ProvisioningRunState_PROVISIONING_RUN_STATE_CANCELLED

	codeConflict     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	codeInProgress   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS
	codeUnknown      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	codeImportRef    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IMPORT_REF_INVALID
	codeContext      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeDenied       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	codeChanged      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED
	codeInUse        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE
	codePlanExpired  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_PLAN_EXPIRED
	codePlanConsumed = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_PLAN_CONSUMED
	codeConfirm      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	codeInvalid      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeAudience     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED
	codeUnavailable  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	codeLimit        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_LIMIT_EXCEEDED
)

func final(s commonv1.ProvisioningRunState) bool {
	return s == runSucceeded || s == runFailed || s == runCancelled
}

// setStep moves s to state and marks the change.
func setStep(s *flowv1.ProjectProvisioningStep, state commonv1.ProvisioningStepState, e *Error, now time.Time) {
	s.State = state
	s.Error = nil
	if e != nil {
		s.Error = e.Proto()
	}
	s.Revision++
	s.UpdatedAt = timestamppb.New(now)
}
