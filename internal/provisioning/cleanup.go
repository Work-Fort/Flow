// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	keptChanged     = commonv1.RetentionReason_RETENTION_REASON_CHANGED
	keptInUse       = commonv1.RetentionReason_RETENTION_REASON_IN_USE
	keptUnsupported = commonv1.RetentionReason_RETENTION_REASON_CLEANUP_UNSUPPORTED
	keptNever       = commonv1.RetentionReason_RETENTION_REASON_NEVER_REMOVED
	keptUnknown     = commonv1.RetentionReason_RETENTION_REASON_OUTCOME_UNKNOWN
	keptUnrevoked   = commonv1.RetentionReason_RETENTION_REASON_REVOCATION_UNCONFIRMED
	keptDenied      = commonv1.RetentionReason_RETENTION_REASON_NOT_AUTHORIZED
)

// cancelOnce does the next thing for a run that is being cancelled: reconcile
// what is in flight, then clean up in the reverse order of creation.
func (e *Engine) cancelOnce(ctx context.Context, r *domain.ProvisioningRun, rec *record) (more bool, err error) {
	now := e.now()
	steps := rec.Run.m.GetSteps()
	open := false
	for _, s := range steps {
		priv := rec.Steps[s.GetStepId()]
		if !inFlight(s, priv) {
			continue
		}
		open = true
		if !priv.NextAt.After(now) {
			return true, e.reconcile(ctx, r, rec, s.GetStepId())
		}
	}
	if open {
		return false, nil
	}
	for _, s := range slices.Backward(steps) {
		id := s.GetStepId()
		priv := rec.Steps[id]
		if priv.Cleaned {
			continue
		}
		if priv.NextAt.After(now) {
			return false, nil // the order matters: nothing overtakes this one
		}
		return true, e.cleanStep(ctx, r, rec, id)
	}
	_, err = e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		rec.Run.m.State = runCancelled
		return nil
	})
	return false, err
}

// inFlight reports whether the outcome of s has to be found out before cleanup.
func inFlight(s *flowv1.ProjectProvisioningStep, priv *stepRecord) bool {
	switch s.GetState() {
	case stepRunning, stepUnknown:
		return true
	case stepWaiting, stepRetryable:
		return priv.Operation != ""
	}
	return false
}

// reconcile finds out what became of a step: an import is cancelled, and any
// other request is repeated with its key, which gives the original result.
func (e *Engine) reconcile(ctx context.Context, r *domain.ProvisioningRun, rec *record, id string) error {
	_, was := rec.step(id)
	var out *outcome
	var callErr error
	if was.Operation != "" {
		var resp combinev1.CancelImportResponse
		callErr = e.services.Call(ctx, ServiceCombine, "/api/v1/provisioning/imports/"+pathID(was.Operation)+"/cancel", &combinev1.CancelImportRequest{
			Context: e.execContext(r, id), IdempotencyKey: r.ID + ":cancel:" + was.Key, OperationId: was.Operation,
		}, &resp)
		out, callErr = importOutcome(resp.GetOperation(), callErr)
	} else if rec.assignsLead(id) && e.checkLeadSupport(ctx, r, rec) != nil {
		callErr = ErrNoAnswer // this Hive can't be asked again, and that says nothing about the first try
	} else {
		out, callErr = e.send(ctx, rec, r, id)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		s, priv := rec.step(id)
		now := e.now()
		if callErr == nil && out.operation == nil {
			e.applyOutcome(rec, s, priv, out)
			return nil
		}
		if callErr == nil {
			op := out.operation
			priv.Operation = op.GetOperationId()
			switch op.GetState() {
			case combinev1.ImportState_IMPORT_STATE_PUBLISHED:
				e.applyOutcome(rec, s, priv, out)
				return nil
			case combinev1.ImportState_IMPORT_STATE_FAILED, combinev1.ImportState_IMPORT_STATE_CANCELLED, combinev1.ImportState_IMPORT_STATE_EXPIRED:
				if op.GetStagedDisposedAt() != nil {
					setStep(s, stepCancelled, nil, now)
					priv.Tries, priv.NextAt = 0, time.Time{}
					return nil
				}
			}
		}
		var refused *Error
		if errors.Is(callErr, ErrUnsupported) || errors.As(callErr, &refused) && refused.Code != codeUnavailable && refused.Code != codeUnknown && refused.Code != codeInProgress {
			if priv.Operation == "" {
				if s.GetState() == stepUnknown {
					rec.giveUp(s, priv, now) // refused now, but an earlier try may have worked
					return nil
				}
				setStep(s, stepCancelled, nil, now)
				priv.Tries, priv.NextAt = 0, time.Time{}
				return nil
			}
			rec.giveUp(s, priv, now)
			return nil
		}
		if priv.Tries++; priv.Tries >= maxTries {
			rec.giveUp(s, priv, now)
			return nil
		}
		priv.NextAt = now.Add(e.backoff(priv.Tries))
		return nil
	})
	return err
}

// giveUp gives a step up whose outcome can't be found out, and reports it.
func (rec *record) giveUp(s *flowv1.ProjectProvisioningStep, priv *stepRecord, now time.Time) {
	kept := &commonv1.RetainedResource{Service: s.GetService(), Kind: s.GetKind(), Name: s.GetTitle(), Reason: keptUnknown, Detail: "It is not known whether this exists. Look for it by name."}
	rec.Run.m.Retained = append(rec.Run.m.Retained, kept)
	setStep(s, stepPermanent, Errorf(codeUnknown, "It could not be found out whether this step worked."), now)
	priv.Cleaned, priv.Tries, priv.NextAt = true, 0, time.Time{}
}

// survivors reports whether anything of the run that refers to the Hive project
// is still there, or could be. An archived channel counts.
func (rec *record) survivors() bool {
	for _, s := range rec.Run.m.GetSteps() {
		if s.GetStepId() == compProject || strings.HasPrefix(s.GetStepId(), prefixRuntime) {
			continue
		}
		priv := rec.Steps[s.GetStepId()]
		if len(s.GetResources()) > 0 && (!priv.Removed || s.GetStepId() == compChannel) || s.GetError().GetCode() == codeUnknown {
			return true
		}
	}
	return false
}

// cleanStep removes what a step created if nobody used it, else reports it.
func (e *Engine) cleanStep(ctx context.Context, r *domain.ProvisioningRun, rec *record, id string) error {
	_, priv := rec.step(id)
	res := rec.resourceOf(id)
	var kept []*commonv1.RetainedResource
	keep := func(why commonv1.RetentionReason, detail string) {
		kept = append(kept, &commonv1.RetainedResource{Service: res.GetService(), Kind: res.GetKind(), Id: res.GetId(), Name: res.GetName(), Url: res.GetUrl(), Reason: why, Detail: detail, CreateRevision: res.GetCreateRevision()})
	}
	removed := false
	var again bool
	switch {
	case res == nil || strings.HasPrefix(id, prefixRuntime):
		// Nothing was created. Drives go with their agent.
	case id == compRepository && priv.Operation != "":
		keep(keptNever, "Imported content is never removed.")
	case id == compProject && rec.survivors():
		keep(keptInUse, "Something that stays refers to this project, an archived channel included.")
	default:
		extra, pending, err := e.remove(ctx, r, id, priv, res)
		kept = append(kept, extra...)
		var refused *Error
		switch {
		case err == nil && !pending:
			removed = true
		case err == nil:
			if again = priv.Tries+1 < maxTries; !again {
				keep(keptUnrevoked, "It is switched off, and its certificate could not be confirmed as revoked.")
				// Its drives, which have the credential, stay with it.
				if s, _ := rec.step(prefixRuntime + strings.TrimPrefix(id, prefixAgent)); s != nil {
					for _, d := range s.GetResources() {
						kept = append(kept, &commonv1.RetainedResource{Service: d.GetService(), Kind: d.GetKind(), Id: d.GetId(), Name: d.GetName(), Url: d.GetUrl(),
							Reason: keptUnrevoked, Detail: "It stays until the certificate of its agent is revoked.", CreateRevision: d.GetCreateRevision()})
					}
				}
			}
		case errors.Is(err, ErrUnsupported):
			keep(keptUnsupported, "The service is too old to remove it safely.")
		case errors.As(err, &refused) && refused.Code == codeChanged:
			keep(keptChanged, "It was changed since it was created.")
		case errors.As(err, &refused) && refused.Code == codeInUse:
			keep(keptInUse, "It is or was used.")
		case errors.As(err, &refused) && refused.Code == codeDenied:
			keep(keptDenied, "You may no longer remove it.")
		default:
			if again = priv.Tries+1 < maxTries; !again {
				keep(keptUnknown, "The service didn't say whether it was removed.")
			}
		}
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		s, priv := rec.step(id)
		if again {
			priv.Tries++
			priv.NextAt = e.now().Add(e.backoff(priv.Tries))
			return nil
		}
		priv.Cleaned, priv.Removed, priv.Tries, priv.NextAt = true, removed, 0, time.Time{}
		for _, o := range priv.Outside {
			kept = append(kept, o.m)
		}
		for _, k := range kept {
			if !slices.ContainsFunc(rec.Run.m.GetRetained(), func(have *commonv1.RetainedResource) bool { return proto.Equal(have, k) }) {
				rec.Run.m.Retained = append(rec.Run.m.Retained, k)
			}
		}
		if removed {
			setStep(s, stepCancelled, nil, e.now())
		}
		return nil
	})
	return err
}

// remove calls the conditional cleanup of a resource, with the key and the
// revision of its creation. It never uses another route.
func (e *Engine) remove(ctx context.Context, r *domain.ProvisioningRun, id string, priv *stepRecord, res *commonv1.ProvisionedResource) (kept []*commonv1.RetainedResource, pending bool, err error) {
	ec := e.execContext(r, "cleanup-"+id)
	key, rev := r.ID+":cleanup:"+shortID(id), res.GetCreateRevision()
	at := pathID(res.GetId())
	switch {
	case id == compBoard:
		_, err = e.flow.DeleteInstance(ctx, SelfCaller, &flowv1.ConditionalDeleteWorkflowInstanceRequest{Context: ec, IdempotencyKey: key, InstanceId: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev})
	case id == compFlowProject:
		_, err = e.flow.DeleteProject(ctx, SelfCaller, &flowv1.ConditionalDeleteFlowProjectRequest{Context: ec, IdempotencyKey: key, ProjectId: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev})
	case id == compChannel:
		err = e.services.Call(ctx, ServiceSharkfin, "/api/v1/provisioning/channels/"+at+"/conditional-archive",
			&sharkfinv1.ConditionalArchiveChannelRequest{Context: ec, IdempotencyKey: key, ChannelUuid: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev}, &sharkfinv1.ConditionalArchiveChannelResponse{})
	case id == compRepository:
		var resp combinev1.ConditionalDeleteRepoResponse
		err = e.services.Call(ctx, ServiceCombine, "/api/v1/provisioning/repos/"+at+"/conditional-delete",
			&combinev1.ConditionalDeleteRepoRequest{Context: ec, IdempotencyKey: key, RepoId: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev}, &resp)
		kept = resp.GetRetained()
	case id == compProject:
		err = e.services.Call(ctx, ServiceHive, "/v1/provisioning/projects/"+at+"/conditional-delete",
			&hivev1.ConditionalDeleteProjectRequest{Context: ec, IdempotencyKey: key, ProjectId: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev}, &hivev1.ConditionalDeleteProjectResponse{})
	default:
		var resp hivev1.ConditionalDeleteAgentResponse
		err = e.services.Call(ctx, ServiceHive, "/v1/provisioning/agents/"+at+"/conditional-delete",
			&hivev1.ConditionalDeleteAgentRequest{Context: ec, IdempotencyKey: key, AgentId: res.GetId(), ExpectedIdempotencyKey: priv.Key, ExpectedRevision: rev}, &resp)
		kept = resp.GetRetained()
		pending = err == nil && resp.GetState() != stepSucceeded && !resp.GetAlreadyRemoved()
	}
	return kept, pending, err
}
