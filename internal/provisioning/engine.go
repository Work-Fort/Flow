// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	planTTL         = 15 * time.Minute
	confirmationTTL = 5 * time.Minute
)

// Person is somebody who signed in, by the exact issuer and subject.
type Person struct{ Issuer, Subject string }

// Store is what the engine needs from the store.
type Store interface {
	domain.ProvisioningStore
	RecordAuditEvent(ctx context.Context, e *domain.AuditEvent) error
}

// Config configures an Engine.
type Config struct {
	Store    Store
	Services Caller
	Flow     FlowPart
	// Authorize checks what a person may do now in a team. It returns an *Error:
	// DELEGATION_DENIED, or UNAVAILABLE if that can't be found out.
	Authorize func(ctx context.Context, issuer, subject, teamID string) error
	// CheckBoard reports whether a template can be used for a board.
	CheckBoard func(ctx context.Context, templateID string) error
	// NewID returns an ID with a prefix.
	NewID func(prefix string) string
	// Publish gets each progress event with the run that it is about. May be nil.
	Publish func(run *domain.ProvisioningRun, ev *flowv1.ProjectProvisioningProgressEvent)
	// Now and Backoff are for tests. Backoff is the wait after the given try.
	Now     func() time.Time
	Backoff func(try int) time.Duration
}

// Engine plans and runs the setup of projects.
type Engine struct {
	store      Store
	services   Caller
	flow       FlowPart
	authorizer func(ctx context.Context, issuer, subject, teamID string) error
	checkBoard func(ctx context.Context, templateID string) error
	newID      func(string) string
	publish    func(*domain.ProvisioningRun, *flowv1.ProjectProvisioningProgressEvent)
	now        func() time.Time
	backoff    func(int) time.Duration

	mu     sync.Mutex
	active map[string]bool
	wake   chan struct{}
	// publishMu keeps the events of a run in order.
	publishMu sync.Mutex
}

// New returns an Engine. Runs go on once Run is called.
func New(cfg Config) *Engine {
	e := &Engine{
		store: cfg.Store, services: cfg.Services, flow: cfg.Flow, authorizer: cfg.Authorize, checkBoard: cfg.CheckBoard,
		newID: cfg.NewID, publish: cfg.Publish, now: cfg.Now, backoff: cfg.Backoff,
		active: map[string]bool{}, wake: make(chan struct{}, 1),
	}
	if e.services == nil {
		e.services = noServices{}
	}
	if e.now == nil {
		e.now = func() time.Time { return time.Now().UTC() }
	}
	if e.backoff == nil {
		e.backoff = func(try int) time.Duration { return min(time.Second<<min(try, 6), time.Minute) }
	}
	return e
}

func (e *Engine) authorize(ctx context.Context, who Person, team string) error {
	return e.authorizer(ctx, who.Issuer, who.Subject, team)
}

func (e *Engine) kick() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

// Start confirms a plan and records its run. created is false for a replay.
func (e *Engine) Start(ctx context.Context, who Person, req *flowv1.StartProjectProvisioningRequest) (run *flowv1.ProjectProvisioningRun, created bool, err error) {
	if !ValidKey(req.GetClientRequestId()) || req.GetPlanId() == "" {
		return nil, false, Errorf(codeContext, "plan_id and client_request_id are required")
	}
	if run, err := e.startedRun(ctx, who, req); run != nil || err != nil {
		return run, false, err
	}
	stored, err := e.store.GetProvisioningPlan(ctx, req.GetPlanId())
	if errors.Is(err, domain.ErrNotFound) || err == nil && (stored.ActorIssuer != who.Issuer || stored.ActorSubject != who.Subject) {
		// The same answer for a plan of somebody else and for none.
		return nil, false, Errorf(codeDenied, "this plan can't be started")
	}
	if err != nil {
		return nil, false, err
	}
	if err := e.authorize(ctx, who, stored.TeamID); err != nil {
		return nil, false, err
	}
	if stored.RunID != "" {
		return nil, false, Errorf(codePlanConsumed, "another request started this plan already")
	}
	if !e.now().Before(stored.ExpiresAt) {
		return nil, false, Errorf(codePlanExpired, "the plan expired; make a new one")
	}
	var plan flowv1.PlanProjectResponse
	if err := wire.Unmarshal([]byte(stored.Plan), &plan); err != nil {
		return nil, false, fmt.Errorf("decode plan %s: %w", stored.ID, err)
	}
	if h, err := Fingerprint(plan.GetChoices()); err != nil || h != stored.ChoicesHash {
		return nil, false, Errorf(codeConfirm, "the plan is not the one that was confirmed; make a new one")
	}
	if !plan.GetCanStart() {
		return nil, false, Errorf(codeConfirm, "parts of the plan are blocked; change it and make a new one")
	}
	now := e.preview(ctx, who, plan.GetChoices())
	if !now.asked {
		return nil, false, Errorf(codeUnavailable, "a service can't be reached; try again")
	}
	if now.hash != stored.AudienceHash || !now.canStart() {
		return nil, false, Errorf(codeConfirm, "something changed since the plan was made; look at a new one")
	}
	r, rec := e.newRun(who, req, &plan)
	if r.Record, err = rec.encode(); err != nil {
		return nil, false, err
	}
	switch err := e.store.StartProvisioningRun(ctx, r); {
	case errors.Is(err, domain.ErrAlreadyExists):
		// Another request was faster: the same one, or another.
		if run, err := e.startedRun(ctx, who, req); run != nil || err != nil {
			return run, false, err
		}
		return nil, false, Errorf(codePlanConsumed, "another request started this plan already")
	case err != nil:
		return nil, false, err
	}
	e.audit(ctx, r, domain.AuditEventProvisioningStarted, "")
	e.announce(r, nil, rec)
	e.kick()
	return rec.Run.m, true, nil
}

// startedRun returns the run that who started with this client request ID, or
// nil without one.
func (e *Engine) startedRun(ctx context.Context, who Person, req *flowv1.StartProjectProvisioningRequest) (*flowv1.ProjectProvisioningRun, error) {
	r, err := e.store.FindProvisioningRun(ctx, who.Issuer, who.Subject, req.GetClientRequestId())
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if err := e.authorize(ctx, who, r.TeamID); err != nil {
		return nil, err
	}
	if r.PlanID != req.GetPlanId() {
		return nil, Errorf(codeConflict, "client_request_id was used for another plan")
	}
	rec, err := decodeRecord(r)
	if err != nil {
		return nil, err
	}
	return rec.Run.m, nil
}

func (e *Engine) newRun(who Person, req *flowv1.StartProjectProvisioningRequest, plan *flowv1.PlanProjectResponse) (*domain.ProvisioningRun, *record) {
	now := e.now()
	c := plan.GetChoices()
	run := &flowv1.ProjectProvisioningRun{
		RunId: e.newID("run"), PlanId: plan.GetPlanId(), ClientRequestId: req.GetClientRequestId(), TeamId: c.GetTeamId(), DisplayName: c.GetDisplayName(),
		State: runRunning, EventVersion: 1, CreatedAt: timestamppb.New(now), UpdatedAt: timestamppb.New(now),
	}
	rec := &record{Steps: map[string]*stepRecord{}, Requests: map[string]*requestRecord{}, Confirmations: map[string]*confirmationRecord{}}
	rec.Run.m, rec.Choices.m = run, c
	for _, comp := range plan.GetComponents() {
		id := comp.GetComponentId()
		run.Steps = append(run.Steps, &flowv1.ProjectProvisioningStep{
			StepId: id, Service: comp.GetService(), Kind: comp.GetKind(), Title: comp.GetName(), State: stepPending, DependsOn: comp.GetDependsOn(),
			UpdatedAt: timestamppb.New(now), Revision: 1,
		})
		s := &stepRecord{Digest: comp.GetAudience().GetDigest()}
		switch id {
		case compRepository:
			s.Audience, s.ImportRef = c.GetRepository().GetAudience(), c.GetRepository().GetImportRef()
		case compChannel:
			s.Audience, s.Members = c.GetChannel().GetAudience(), c.GetChannel().GetMembers()
		}
		rec.Steps[id] = s
		newInput(run.GetRunId(), id, s)
	}
	return &domain.ProvisioningRun{
		ID: run.GetRunId(), PlanID: plan.GetPlanId(), ClientRequestID: req.GetClientRequestId(), ActorIssuer: who.Issuer, ActorSubject: who.Subject,
		TeamID: c.GetTeamId(), CreatedAt: now,
	}, rec
}

// newInput gives s the key for a new input. The same input keeps its key.
func newInput(runID, stepID string, s *stepRecord) {
	s.Generation++
	s.Key = runID + ":" + shortID(stepID) + ":" + strconv.Itoa(s.Generation)
	s.Hash, s.Operation, s.ResumeKey, s.Tries, s.NextAt = "", "", "", 0, time.Time{}
}

// shortID keeps keys within MaxKeyLength, whatever an agent's ID is.
func shortID(id string) string {
	if len(id) <= 60 {
		return id
	}
	return digest([]byte(id))
}

// errNoChange ends an update without a write.
var errNoChange = errors.New("no change")

// update changes a run in one transaction. change can run more than once, on a
// fresh copy each time, and must not call other services.
func (e *Engine) update(ctx context.Context, id string, change func(r *domain.ProvisioningRun, rec *record) error) (*record, error) {
	for range 20 {
		r, err := e.store.GetProvisioningRun(ctx, id)
		if err != nil {
			return nil, err
		}
		rec, err := decodeRecord(r)
		if err != nil {
			return nil, err
		}
		before := proto.Clone(rec.Run.m).(*flowv1.ProjectProvisioningRun)
		if err := change(r, rec); errors.Is(err, errNoChange) {
			return rec, nil
		} else if err != nil {
			return rec, err
		}
		run := rec.Run.m
		visible := !proto.Equal(before, run)
		if visible {
			run.EventVersion++
			run.UpdatedAt = timestamppb.New(e.now())
			if final(run.GetState()) && run.FinishedAt == nil {
				run.FinishedAt = run.UpdatedAt
			}
		}
		r.Final = final(run.GetState())
		if r.Record, err = rec.encode(); err != nil {
			return nil, err
		}
		// Held over the write, so that events leave in the order of their versions.
		e.publishMu.Lock()
		err = e.store.UpdateProvisioningRun(ctx, r)
		if err == nil && visible {
			e.announce(r, before, rec)
		}
		e.publishMu.Unlock()
		if errors.Is(err, domain.ErrProvisioningRunChanged) {
			continue
		}
		return rec, err
	}
	return nil, Errorf(codeUnavailable, "the run changes too fast; try again")
}

func (e *Engine) announce(r *domain.ProvisioningRun, before *flowv1.ProjectProvisioningRun, rec *record) {
	if e.publish == nil {
		return
	}
	run := rec.Run.m
	e.publish(r, proto.Clone(&flowv1.ProjectProvisioningProgressEvent{
		Type: "project_provisioning", RunId: run.GetRunId(), EventVersion: run.GetEventVersion(), State: run.GetState(),
		ChangedSteps: rec.changedSince(before), Retained: run.GetRetained(), WaitingReason: run.GetWaitingReason(), OccurredAt: run.GetUpdatedAt(),
	}).(*flowv1.ProjectProvisioningProgressEvent))
}

// readable returns the run if who may read it now.
func (e *Engine) readable(ctx context.Context, who Person, id string) (*domain.ProvisioningRun, *record, error) {
	r, err := e.store.GetProvisioningRun(ctx, id)
	if errors.Is(err, domain.ErrNotFound) || err == nil && (r.ActorIssuer != who.Issuer || r.ActorSubject != who.Subject) {
		return nil, nil, Errorf(codeDenied, "you can't read this run")
	}
	if err != nil {
		return nil, nil, err
	}
	if err := e.authorize(ctx, who, r.TeamID); err != nil {
		return nil, nil, err
	}
	rec, err := decodeRecord(r)
	return r, rec, err
}

// MayRead reports whether who may read a run now.
func (e *Engine) MayRead(ctx context.Context, who Person, r *domain.ProvisioningRun) bool {
	return r.ActorIssuer == who.Issuer && r.ActorSubject == who.Subject && e.authorize(ctx, who, r.TeamID) == nil
}

// Get returns a run.
func (e *Engine) Get(ctx context.Context, who Person, id string) (*flowv1.ProjectProvisioningRun, error) {
	_, rec, err := e.readable(ctx, who, id)
	if err != nil {
		return nil, err
	}
	return rec.Run.m, nil
}

// List returns a page of the runs of who that they may read now.
func (e *Engine) List(ctx context.Context, who Person, req *flowv1.ListProjectProvisioningsRequest) (*flowv1.ListProjectProvisioningsResponse, error) {
	size := int(req.GetPageSize())
	if size == 0 {
		size = 20
	}
	if size < 1 || size > 100 {
		return nil, fmt.Errorf("%w: page_size must be 1 to 100", domain.ErrValidation)
	}
	q := domain.ProvisioningRunQuery{ActorIssuer: who.Issuer, ActorSubject: who.Subject, OpenOnly: req.GetActiveOnly(), Limit: size + 1}
	if req.GetPageToken() != "" {
		raw, err := base64.RawURLEncoding.DecodeString(req.GetPageToken())
		at, id, ok := strings.Cut(string(raw), ":")
		ms, numErr := strconv.ParseInt(at, 10, 64)
		if err != nil || !ok || numErr != nil || id == "" {
			return nil, fmt.Errorf("%w: page_token is not valid", domain.ErrValidation)
		}
		q.Before, q.BeforeID = time.UnixMilli(ms), id
	}
	rows, err := e.store.ListProvisioningRuns(ctx, q)
	if err != nil {
		return nil, err
	}
	resp := &flowv1.ListProjectProvisioningsResponse{}
	if len(rows) > size {
		rows = rows[:size]
		last := rows[size-1]
		resp.NextPageToken = base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d:%s", last.CreatedAt.UnixMilli(), last.ID))
	}
	teams := map[string]error{}
	for _, r := range rows {
		err, known := teams[r.TeamID]
		if !known {
			err = e.authorize(ctx, who, r.TeamID)
			teams[r.TeamID] = err
		}
		if err != nil {
			if CodeOf(err) == codeDenied {
				continue
			}
			return nil, err
		}
		rec, err := decodeRecord(r)
		if err != nil {
			return nil, err
		}
		resp.Runs = append(resp.Runs, rec.Run.m)
	}
	return resp, nil
}

// replay looks up an earlier request with the same key. A key that was used for
// another request is refused.
func (rec *record) replay(kind, step, key string, req proto.Message) (name, hash string, earlier *requestRecord, err error) {
	if !ValidKey(key) {
		return "", "", nil, Errorf(codeContext, "idempotency_key is required and has at most %d characters", MaxKeyLength)
	}
	if hash, err = Fingerprint(req); err != nil {
		return "", "", nil, err
	}
	name = kind + "/" + step + "/" + key
	earlier = rec.Requests[name]
	if earlier != nil && earlier.Hash != hash {
		return "", "", nil, Errorf(codeConflict, "idempotency_key was used for another request")
	}
	return name, hash, earlier, nil
}

// Retry tries a step again that is FAILED_RETRYABLE, with the same input.
func (e *Engine) Retry(ctx context.Context, who Person, runID, stepID string, req *flowv1.RetryProjectStepRequest) (*flowv1.ProjectProvisioningRun, error) {
	r, rec, err := e.readable(ctx, who, runID)
	if err != nil {
		return nil, err
	}
	if _, _, earlier, err := rec.replay("retry", stepID, req.GetIdempotencyKey(), req); err != nil {
		return nil, err
	} else if earlier != nil {
		return rec.Run.m, nil
	}
	// An import that ended can't be sent again with its key.
	ended := ""
	if s, priv := rec.step(stepID); s != nil && s.GetState() == stepRetryable && priv.Operation != "" {
		op, err := e.importStatus(ctx, r, stepID, priv.Operation)
		if err != nil {
			return nil, err
		}
		if err := importReplaceable(op); err != nil {
			return nil, err
		}
		ended = priv.Operation
	}
	rec, err = e.update(ctx, runID, func(_ *domain.ProvisioningRun, rec *record) error {
		name, hash, earlier, err := rec.replay("retry", stepID, req.GetIdempotencyKey(), req)
		if err != nil {
			return err
		}
		if earlier != nil {
			return errNoChange
		}
		s, priv := rec.step(stepID)
		switch {
		case s == nil:
			return fmt.Errorf("%w: step", domain.ErrNotFound)
		case s.GetState() == stepWaiting:
			return Errorf(codeConfirm, "this step waits for you; confirm it first")
		case rec.Run.m.GetState() == runCancelRequested || final(rec.Run.m.GetState()):
			return Errorf(codeInProgress, "the run is being cancelled or is over")
		case s.GetState() == stepUnknown:
			priv.NextAt = time.Time{} // reconcile now
		case s.GetState() != stepRetryable:
			return Errorf(codeInProgress, "only a step that failed for now can be tried again")
		default:
			if priv.Operation != ended {
				return Errorf(codeInProgress, "the step changed; try again")
			}
			if ended != "" {
				newInput(runID, stepID, priv)
			}
			priv.Tries, priv.NextAt = 0, time.Time{}
			setStep(s, stepPending, nil, e.now())
		}
		rec.Requests[name] = &requestRecord{Hash: hash}
		rec.settleRun()
		return nil
	})
	if err != nil {
		return nil, err
	}
	e.audit(ctx, r, domain.AuditEventProvisioningRetried, stepID)
	e.kick()
	return rec.Run.m, nil
}

// Cancel cancels a run. A run that is over stays as it is.
func (e *Engine) Cancel(ctx context.Context, who Person, runID string, req *flowv1.CancelProjectProvisioningRequest) (*flowv1.ProjectProvisioningRun, error) {
	r, _, err := e.readable(ctx, who, runID)
	if err != nil {
		return nil, err
	}
	changed := false
	rec, err := e.update(ctx, runID, func(_ *domain.ProvisioningRun, rec *record) error {
		changed = false
		name, hash, earlier, err := rec.replay("cancel", "", req.GetIdempotencyKey(), req)
		if err != nil {
			return err
		}
		if earlier != nil {
			return errNoChange
		}
		rec.Requests[name] = &requestRecord{Hash: hash}
		run := rec.Run.m
		if final(run.GetState()) || run.GetState() == runCancelRequested {
			return nil
		}
		changed = true
		run.State, run.WaitingReason, rec.NoAuthority = runCancelRequested, "", false
		for _, s := range run.GetSteps() {
			priv := rec.Steps[s.GetStepId()]
			priv.Tries, priv.NextAt = 0, time.Time{}
			switch {
			case s.GetState() == stepPending, s.GetState() == stepWaiting && priv.Operation == "", s.GetState() == stepRetryable && priv.Operation == "" && refusedClearly(s):
				setStep(s, stepCancelled, nil, e.now())
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if changed {
		e.audit(ctx, r, domain.AuditEventProvisioningCancelled, "")
	}
	e.kick()
	return rec.Run.m, nil
}

// refusedClearly reports whether the last attempt was refused before any effect.
func refusedClearly(s *flowv1.ProjectProvisioningStep) bool {
	code := s.GetError().GetCode()
	return s.GetError() != nil && code != codeUnknown && code != codeInProgress
}

func (e *Engine) audit(ctx context.Context, r *domain.ProvisioningRun, typ domain.AuditEventType, step string) {
	e.recordAudit(ctx, typ, map[string]string{
		"run_id": r.ID, "plan_id": r.PlanID, "team_id": r.TeamID, "step_id": step,
		"actor_issuer": r.ActorIssuer, "actor_subject": r.ActorSubject, "caller": SelfCaller,
	}, r.ActorSubject)
}
