// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"fmt"
	"net/url"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

// pathID escapes an ID for a path.
func pathID(id string) string { return url.PathEscape(id) }

// importReplaceable returns nil if another import may take the place of op: it
// ended without a repository, and its staged content is gone.
func importReplaceable(op *combinev1.ImportOperation) error {
	e := &Error{Code: codeInProgress, Message: "the earlier import is not over yet, or still has staged content", OperationID: op.GetOperationId()}
	switch op.GetState() {
	case combinev1.ImportState_IMPORT_STATE_FAILED, combinev1.ImportState_IMPORT_STATE_CANCELLED, combinev1.ImportState_IMPORT_STATE_EXPIRED:
		if op.GetStagedDisposedAt() != nil {
			return nil
		}
	case combinev1.ImportState_IMPORT_STATE_PENDING, combinev1.ImportState_IMPORT_STATE_RUNNING, combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION, combinev1.ImportState_IMPORT_STATE_PUBLISHED:
	default:
		e.Code, e.Message = codeUnknown, "it is not known yet whether the earlier import worked"
	}
	return e
}

// previewStep asks how a waiting step would look with in.
func (e *Engine) previewStep(ctx context.Context, who Person, rec *record, stepID string, in *flowv1.ProjectStepInputs) (*flowv1.ComponentPlan, error) {
	s, _ := rec.step(stepID)
	comp := &flowv1.ComponentPlan{ComponentId: stepID, Service: s.GetService(), Kind: s.GetKind(), Name: s.GetTitle()}
	p := &preview{asked: true}
	// Agents that exist are in the team already.
	var planned []string
	for _, id := range agentIDs(rec.Choices.m) {
		if a, _ := rec.step(prefixAgent + id); a.GetState() != stepSucceeded {
			planned = append(planned, id)
		}
	}
	switch stepID {
	case compRepository:
		if _, ok := channelModes[in.GetAudience()]; in.GetAudience() == scopeMembers || !ok && in.GetAudience() != scopePublic {
			return nil, Errorf(codeAudience, "a repository can't be limited to these people")
		}
		// The reference of an import that waits is used up, so it isn't asked about.
		e.repoPreview(ctx, p, comp, who, rec.Choices.m, in.GetAudience(), in.GetReplacementImportRef(), rec.Run.m.GetProjectId(), planned)
	case compChannel:
		if _, ok := channelModes[in.GetAudience()]; !ok {
			return nil, Errorf(codeAudience, "a channel can't have this audience")
		}
		e.channelPreview(ctx, p, comp, who, rec.Choices.m, in.GetAudience(), in.GetMembers(), planned, true)
	default:
		return nil, Errorf(codeConfirm, "this step has nothing to confirm")
	}
	if !p.asked {
		return nil, Errorf(codeUnavailable, "the service can't be reached; try again")
	}
	settle(comp)
	return comp, nil
}

// RefreshConfirmation previews a step that waits for the person. The step
// doesn't change. created is false for a replay.
func (e *Engine) RefreshConfirmation(ctx context.Context, who Person, runID, stepID string, req *flowv1.RefreshProjectStepConfirmationRequest) (c *flowv1.ProjectStepConfirmation, created bool, err error) {
	r, rec, err := e.readable(ctx, who, runID)
	if err != nil {
		return nil, false, err
	}
	name, hash, earlier, err := rec.replay("refresh", stepID, req.GetIdempotencyKey(), req)
	if err != nil {
		return nil, false, err
	}
	if earlier != nil {
		return rec.Confirmations[earlier.Confirmation].Confirmation.m, false, nil
	}
	s, priv := rec.step(stepID)
	if s == nil {
		return nil, false, fmt.Errorf("%w: step", domain.ErrNotFound)
	}
	if s.GetState() != stepWaiting || rec.Run.m.GetState() == runCancelRequested || final(rec.Run.m.GetState()) {
		return nil, false, Errorf(codeInProgress, "this step doesn't wait for you")
	}
	in := proto.Clone(req.GetProposedInputs()).(*flowv1.ProjectStepInputs)
	if req.GetProposedInputs() == nil {
		in = &flowv1.ProjectStepInputs{Audience: priv.Audience, Members: priv.Members}
	}
	if len(in.GetMembers()) > 0 && (stepID != compChannel || in.GetAudience() != scopeMembers) {
		return nil, false, Errorf(codeAudience, "members can only be named for a channel for members")
	}
	expires := e.now().Add(confirmationTTL)
	if priv.Operation != "" {
		op, err := e.importStatus(ctx, r, stepID, priv.Operation)
		if err != nil {
			return nil, false, unsettled(err, priv.Operation)
		}
		if in.GetReplacementImportRef() != "" {
			if err := importReplaceable(op); err != nil {
				return nil, false, err
			}
		} else if op.GetState() != combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION {
			return nil, false, &Error{Code: codeImportRef, Message: "this import can't go on; make a new import reference", OperationID: priv.Operation}
		} else if until := op.GetStagedUntil(); until != nil && until.AsTime().Before(expires) {
			expires = until.AsTime()
		}
	} else if in.GetReplacementImportRef() != "" && priv.ImportRef == "" {
		return nil, false, Errorf(codeImportRef, "this repository isn't imported with a reference")
	}
	comp, err := e.previewStep(ctx, who, rec, stepID, in)
	if err != nil {
		return nil, false, err
	}
	c = &flowv1.ProjectStepConfirmation{
		ConfirmationId: e.newID("cnf"), ExpiresAt: timestamppb.New(expires), RunId: runID, StepId: stepID, StepRevision: s.GetRevision(),
		ProposedInputs: in, Audience: comp.GetAudience(), BlockedReasons: append(comp.GetBlockedReasons(), comp.GetConflicts()...),
	}
	if comp.GetAvailability() != available && len(c.GetBlockedReasons()) == 0 {
		c.BlockedReasons = append(c.BlockedReasons, reason("unsupported", "", "The service can't do this."))
	}
	created = true
	_, err = e.update(ctx, runID, func(_ *domain.ProvisioningRun, rec *record) error {
		_, _, earlier, err := rec.replay("refresh", stepID, req.GetIdempotencyKey(), req)
		if err != nil {
			return err
		}
		if earlier != nil {
			created, c = false, rec.Confirmations[earlier.Confirmation].Confirmation.m
			return errNoChange
		}
		rec.Requests[name] = &requestRecord{Hash: hash, Confirmation: c.GetConfirmationId()}
		rec.Confirmations[c.GetConfirmationId()] = &confirmationRecord{Confirmation: protoJSON[*flowv1.ProjectStepConfirmation]{c}}
		return nil
	})
	return c, created, err
}

// unsettled turns a call without an answer into a refusal that names the import.
func unsettled(err error, operation string) error {
	if CodeOf(err) != 0 {
		return err
	}
	return &Error{Code: codeUnknown, Message: "Combine doesn't say how the import went; try again", OperationID: operation}
}

// Confirm accepts a confirmation once and lets the step go on.
func (e *Engine) Confirm(ctx context.Context, who Person, runID, stepID string, req *flowv1.ConfirmProjectStepRequest) (*flowv1.ProjectProvisioningRun, error) {
	stale := Errorf(codeConfirm, "this confirmation can't be used any more; ask for a new one")
	r, rec, err := e.readable(ctx, who, runID)
	if err != nil {
		if r, getErr := e.store.GetProvisioningRun(ctx, runID); getErr == nil && (r.ActorIssuer != who.Issuer || r.ActorSubject != who.Subject) {
			return nil, stale // a confirmation of somebody else is of no use
		}
		return nil, err
	}
	if _, _, earlier, err := rec.replay("confirm", stepID, req.GetIdempotencyKey(), req); err != nil {
		return nil, err
	} else if earlier != nil {
		return rec.Run.m, nil
	}
	valid := func(rec *record) *flowv1.ProjectStepConfirmation {
		c := rec.Confirmations[req.GetConfirmationId()]
		s, _ := rec.step(stepID)
		if c == nil || c.Used || s == nil || s.GetState() != stepWaiting || rec.Run.m.GetState() == runCancelRequested ||
			c.Confirmation.m.GetStepId() != stepID || c.Confirmation.m.GetStepRevision() != s.GetRevision() ||
			!e.now().Before(c.Confirmation.m.GetExpiresAt().AsTime()) || len(c.Confirmation.m.GetBlockedReasons()) > 0 {
			return nil
		}
		return c.Confirmation.m
	}
	c := valid(rec)
	if c == nil {
		return nil, stale
	}
	comp, err := e.previewStep(ctx, who, rec, stepID, c.GetProposedInputs())
	if err != nil {
		return nil, err
	}
	if comp.GetAvailability() != available || comp.GetAudience().GetDigest() != c.GetAudience().GetDigest() {
		return nil, stale
	}
	rec, err = e.update(ctx, runID, func(_ *domain.ProvisioningRun, rec *record) error {
		name, hash, earlier, err := rec.replay("confirm", stepID, req.GetIdempotencyKey(), req)
		if err != nil {
			return err
		}
		if earlier != nil {
			return errNoChange
		}
		c := valid(rec)
		if c == nil {
			return stale
		}
		s, priv := rec.step(stepID)
		in := c.GetProposedInputs()
		priv.Audience, priv.Members, priv.Digest = in.GetAudience(), in.GetMembers(), c.GetAudience().GetDigest()
		if priv.Operation != "" && in.GetReplacementImportRef() == "" {
			// The same import goes on with its staged content.
			priv.ResumeKey = runID + ":resume:" + c.GetConfirmationId()
			priv.Tries, priv.NextAt = 0, time.Time{}
		} else {
			if ref := in.GetReplacementImportRef(); ref != "" {
				priv.ImportRef = ref
			}
			newInput(runID, stepID, priv)
			s.Attempt++
		}
		setStep(s, stepRunning, nil, e.now())
		rec.Confirmations[c.GetConfirmationId()].Used = true
		rec.Requests[name] = &requestRecord{Hash: hash}
		rec.settleRun()
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.audit(ctx, r, domain.AuditEventProvisioningConfirmed, stepID)
	e.kick()
	return rec.Run.m, nil
}
