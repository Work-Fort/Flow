// SPDX-License-Identifier: Apache-2.0

// Package ceremony runs the life of hardware-key ceremonies
// (workfort.flow.v1/ceremony.proto): who may confirm which exact action, which
// service won the claim to carry it out, and what it reported. It never sees the
// ceremony itself, and nothing secret has a place in it.
package ceremony

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/internal/domain"
)

// How long a request lives.
const (
	DefaultTTL = 10 * time.Minute
	MaxTTL     = 30 * time.Minute
)

// SweepInterval is how often Run ends requests whose time ran out.
const SweepInterval = 15 * time.Second

// gateRetry is how long Run keeps trying to move an item whose ceremony is READY.
const gateRetry = time.Hour

const (
	pending    = domain.CeremonyStatePending
	inProgress = domain.CeremonyStateInProgress
	ready      = domain.CeremonyStateReady
	failed     = domain.CeremonyStateFailed
	expired    = domain.CeremonyStateExpired
	cancelled  = domain.CeremonyStateCancelled
	unknown    = domain.CeremonyStateUnknownOutcome
)

const (
	none         = domain.CeremonyErrorNone
	errPRF       = domain.CeremonyErrorPRFUnsupported
	errCancelled = domain.CeremonyErrorCancelled
	errWrongKey  = domain.CeremonyErrorWrongKey
	errExpired   = domain.CeremonyErrorExpired
	errBinding   = domain.CeremonyErrorBindingMismatch
	errOrigin    = domain.CeremonyErrorOriginMismatch
	errReplay    = domain.CeremonyErrorReplayRejected
	errUnready   = domain.CeremonyErrorRecipientUnready
	errClaim     = domain.CeremonyErrorClaimConflict
	errStale     = domain.CeremonyErrorStaleRegistration
	errService   = domain.CeremonyErrorUnauthorizedService
	errOperator  = domain.CeremonyErrorUnauthorizedOperator
	errDelivery  = domain.CeremonyErrorDeliveryFailed
	errUnknown   = domain.CeremonyErrorUnknownOutcome
)

// Refused is a call that the contract refuses with a code.
type Refused struct{ Code domain.CeremonyErrorCode }

func (e *Refused) Error() string {
	return "ceremony refused: " + flowv1.CeremonyErrorCode(e.Code).String()
}

func refuse(code domain.CeremonyErrorCode) error { return &Refused{Code: code} }

// ErrUnavailable means that a registration couldn't be read. Nothing changed.
var ErrUnavailable = errors.New("a registration that the ceremony depends on can't be read now")

// Origins reads the registered ceremony origins, live and never from a cache.
type Origins interface {
	CeremonyOrigins(ctx context.Context) ([]*pylonv1.CeremonyOrigin, error)
}

// Caller is who calls, as their credential proves it.
type Caller struct {
	// Issuer is empty for a client certificate or a key.
	Issuer, Subject, Username, Kind string
	// Service is set if the credential is one that a service can have.
	Service bool
	// ReadAll and Deliver are rights that the policy names for the caller.
	ReadAll, Deliver bool
}

func (c Caller) person(issuer, subject string) bool {
	return c.Issuer != "" && c.Subject != "" && c.Issuer == issuer && c.Subject == subject
}

func (c Caller) requested(r *domain.CeremonyRequest) bool {
	q := r.Requester
	return c.Subject != "" && c.Issuer == q.Issuer && c.Subject == q.Subject
}

func (c Caller) operates(r *domain.CeremonyRequest) bool {
	return c.person(r.Binding.OperatorIssuer, r.Binding.OperatorSubject)
}

func (c Caller) delivers(r *domain.CeremonyRequest) bool {
	return c.Service && c.Subject != "" && c.Subject == r.Binding.DeliveryServiceID
}

// MayRead is the one rule for reads, lists, counts and stream frames.
func (c Caller) MayRead(r *domain.CeremonyRequest) bool {
	return c.ReadAll || c.requested(r) || c.operates(r) || c.delivers(r)
}

// Config is what a Service needs. Origins, Principals, Publish and Advance may be
// nil: without the first two nothing can be created or claimed.
type Config struct {
	Store   domain.Store
	Origins Origins
	// Principals is Hive's directory, and Issuer the OIDC issuer of its people.
	Principals domain.PrincipalDirectory
	Issuer     string
	FortID     string
	// Publish tells the streams of a new or changed ceremony.
	Publish func(*domain.CeremonyRequest)
	// Advance moves an item whose gate waited for a ceremony.
	Advance func(ctx context.Context, workItemID, stepID string) error
	Now     func() time.Time
	NewID   func() string
}

// Service implements the calls of /v1/ceremonies.
type Service struct{ cfg Config }

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.NewID == nil {
		cfg.NewID = func() string { return "cer_" + randomHex(16) }
	}
	return &Service{cfg: cfg}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// claimID is the ID of the winning claim, or empty.
func claimID(r *domain.CeremonyRequest) string {
	if r.Claim == nil {
		return ""
	}
	return r.Claim.ClaimID
}

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Service) publish(r *domain.CeremonyRequest) {
	if s.cfg.Publish != nil {
		s.cfg.Publish(r.Clone())
	}
}

// live is what a decision needs from other services.
type live struct {
	origin *pylonv1.CeremonyOrigin // nil: not registered
	// operator is set if the pair is exactly one person of the fort.
	operator bool
}

func (s *Service) read(ctx context.Context, originID, issuer, subject string) (live, error) {
	var l live
	if s.cfg.Origins == nil {
		return l, fmt.Errorf("%w: no Pylon is configured", ErrUnavailable)
	}
	origins, err := s.cfg.Origins.CeremonyOrigins(ctx)
	if err != nil {
		return l, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	for _, o := range origins {
		if o.GetId() != originID {
			continue
		}
		if l.origin != nil {
			return l, fmt.Errorf("%w: Pylon lists an origin twice", ErrUnavailable)
		}
		l.origin = o
	}
	// People of any other issuer, and the agents' stand-in, are never operators.
	if s.cfg.Issuer == "" || issuer != s.cfg.Issuer {
		return l, nil
	}
	if s.cfg.Principals == nil {
		return l, fmt.Errorf("%w: no directory of people is configured", ErrUnavailable)
	}
	list, err := s.cfg.Principals.ListPrincipals(ctx)
	if err != nil {
		return l, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	n := 0
	for _, p := range list {
		if p.Principal == subject {
			n++
			l.operator = p.Kind == "user" && p.Enabled
		}
	}
	l.operator = l.operator && n == 1
	return l, nil
}

// current reports why b is not, or no longer, what the registrations, the linked
// gate and the policy allow ("What may be asked for" and "Current bindings").
func current(b *domain.CeremonyBinding, f *domain.CeremonyFacts, l live) domain.CeremonyErrorCode {
	rcp := f.Registry.Recipient(b.TargetNodeID, b.RecipientID)
	switch {
	case l.origin == nil || l.origin.GetRevision() != b.CeremonyRegistrationRevision,
		rcp == nil || rcp.KeyFingerprint != b.RecipientKeyFingerprint || rcp.DeliveryServiceID != b.DeliveryServiceID:
		return errStale
	case !l.operator:
		return errOperator
	}
	if b.LinkedWorkItemID != "" {
		g := f.Gate
		if g == nil || g.Kind != domain.GateKindCeremony || g.Digest != g.ComputeDigest() ||
			g.Action[domain.CeremonyGateRevision] != b.LinkedGateRevision ||
			g.Action[domain.CeremonyGateAction] != b.Action ||
			g.Action[domain.CeremonyGateNode] != b.TargetNodeID ||
			g.Action[domain.CeremonyGateReceiver] != b.RecipientID ||
			g.Action[domain.CeremonyGateSource] != b.SourceRevisionDigest ||
			g.Action[domain.CeremonyGateService] != b.DeliveryServiceID {
			return errBinding
		}
		if g.Action[domain.CeremonyGateOrigin] != b.CeremonyOriginID {
			return errOrigin
		}
		if g.Action[domain.CeremonyGateIssuer] != b.OperatorIssuer || g.Action[domain.CeremonyGateSubject] != b.OperatorSubject {
			return errOperator
		}
	}
	allowed := f.Registry.Action(b.Action, b.TargetNodeID, b.RecipientID)
	switch {
	case allowed == nil:
		return errBinding
	case !slices.Contains(allowed.OriginIDs, b.CeremonyOriginID):
		return errOrigin
	case !slices.Contains(allowed.Operators, domain.CeremonyPerson{Issuer: b.OperatorIssuer, Subject: b.OperatorSubject}):
		return errOperator
	}
	return none
}

// Create stores a new request and answers with its handoff. The caller has the
// right to ask, and the right to link the gate if req names one.
func (s *Service) Create(ctx context.Context, c Caller, req *flowv1.CreateCeremonyRequest) (*domain.CeremonyRequest, error) {
	ttl, err := checkCreate(req)
	if err != nil {
		return nil, err
	}
	if s.cfg.FortID == "" {
		return nil, fmt.Errorf("%w: the fort has no ID configured", ErrUnavailable)
	}
	l, err := s.read(ctx, req.GetCeremonyOriginId(), req.GetOperatorIssuer(), req.GetOperatorSubject())
	if err != nil {
		return nil, err
	}
	if l.origin == nil {
		return nil, refuse(errStale)
	}
	reg, err := s.cfg.Store.GetCeremonyRegistry(ctx)
	if err != nil {
		return nil, err
	}
	rcp := reg.Recipient(req.GetTargetNodeId(), req.GetRecipientId())
	if rcp == nil {
		return nil, refuse(errStale)
	}
	now := s.cfg.Now().UTC().Truncate(time.Millisecond)
	b := domain.CeremonyBinding{
		FortID: s.cfg.FortID, RequestID: s.cfg.NewID(),
		CeremonyOriginID: req.GetCeremonyOriginId(), CeremonyRegistrationRevision: l.origin.GetRevision(),
		DeliveryServiceID: rcp.DeliveryServiceID, TargetNodeID: rcp.TargetNodeID, RecipientID: rcp.RecipientID,
		RecipientKeyFingerprint: rcp.KeyFingerprint, Action: req.GetAction(), SourceRevisionDigest: req.GetSourceRevisionDigest(),
		OperatorIssuer: req.GetOperatorIssuer(), OperatorSubject: req.GetOperatorSubject(),
		ExpiresAt:        time.Unix(now.Add(ttl).Unix(), 0).UTC(),
		LinkedWorkItemID: req.GetLinkedWorkItemId(), LinkedGateStepID: req.GetLinkedGateStepId(), LinkedGateRevision: req.GetLinkedGateRevision(),
	}
	r := &domain.CeremonyRequest{Binding: b, SubjectDigest: domain.CeremonyDigest(&b), State: pending,
		Requester: domain.CeremonyRequester{ID: c.Subject, Subject: c.Subject, Username: c.Username, Kind: c.Kind, Issuer: c.Issuer},
		Handoff: &domain.CeremonyHandoff{TransactionID: b.RequestID, CeremonyOriginID: b.CeremonyOriginID,
			CeremonyRegistrationRevision: b.CeremonyRegistrationRevision},
		CreatedAt: now, UpdatedAt: now}
	rec := &domain.CeremonyRecord{Request: r, Audit: auditEvent(domain.AuditEventCeremonyCreated, c.actor(), r, none, now)}
	err = s.cfg.Store.CreateCeremony(ctx, rec, func(f *domain.CeremonyFacts) error {
		if code := current(&b, f, l); code != none {
			return refuse(code)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.publish(r)
	return r, nil
}

func (c Caller) actor() string { return c.Subject }

// auditEvent describes r. It names no text that a caller could choose freely.
func auditEvent(typ domain.AuditEventType, actor string, r *domain.CeremonyRequest, end domain.CeremonyErrorCode, at time.Time) *domain.AuditEvent {
	b := &r.Binding
	m := map[string]any{
		"request_id": b.RequestID, "state": flowv1.CeremonyState(r.State).String(), "subject_digest": r.SubjectDigest, "action": b.Action,
		"target_node_id": b.TargetNodeID, "recipient_id": b.RecipientID, "delivery_service_id": b.DeliveryServiceID,
		"ceremony_origin_id": b.CeremonyOriginID, "ceremony_registration_revision": b.CeremonyRegistrationRevision,
		"operator_issuer": b.OperatorIssuer, "operator_subject": b.OperatorSubject,
	}
	if r.ErrorCode != none {
		m["error_code"] = flowv1.CeremonyErrorCode(r.ErrorCode).String()
	}
	if end != none {
		m["ended_by"] = flowv1.CeremonyErrorCode(end).String()
	}
	if b.LinkedWorkItemID != "" {
		m["work_item_id"], m["step_id"] = b.LinkedWorkItemID, b.LinkedGateStepID
	}
	payload, _ := json.Marshal(m) // strings and numbers only
	return &domain.AuditEvent{Type: typ, AgentID: actor, OccurredAt: at, Payload: payload}
}

// move changes the state of rec.
func move(rec *domain.CeremonyRecord, to domain.CeremonyState, code domain.CeremonyErrorCode, actor string, now time.Time) {
	r := rec.Request
	r.State, r.ErrorCode, r.Handoff, r.UpdatedAt = to, code, nil, now
	typ := domain.AuditEventCeremonyEnded
	switch to {
	case inProgress:
		typ = domain.AuditEventCeremonyClaimed
	case ready:
		typ = domain.AuditEventCeremonyReady
	}
	rec.Audit = auditEvent(typ, actor, r, rec.EndCode, now)
}

// end is what Flow itself does with an open request that can't go on: after a
// claim nobody can tell whether the action was carried out.
func end(rec *domain.CeremonyRecord, code domain.CeremonyErrorCode, now time.Time) {
	rec.EndCode = code
	switch {
	case rec.Request.State == inProgress:
		move(rec, unknown, errUnknown, "system:ceremony", now)
	case code == errExpired:
		move(rec, expired, errExpired, "system:ceremony", now)
	default:
		move(rec, failed, code, "system:ceremony", now)
	}
}

// expire ends rec if its time ran out.
func expire(rec *domain.CeremonyRecord, now time.Time) {
	if rec.Open() && !now.Before(rec.Request.Binding.ExpiresAt) {
		end(rec, errExpired, now)
	}
}

// update runs decide on the locked request, after ending it if its time ran out.
func (s *Service) update(ctx context.Context, id, receiptKey string, decide func(*domain.CeremonyRecord, *domain.CeremonyFacts, time.Time) error) (*domain.CeremonyRecord, error) {
	rec, changed, err := s.cfg.Store.UpdateCeremony(ctx, id, receiptKey, func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
		now := s.cfg.Now().UTC().Truncate(time.Millisecond)
		expire(rec, now)
		return decide(rec, f, now)
	})
	if changed {
		s.publish(rec.Request)
	}
	return rec, err
}

// Get returns a request that the caller may read.
func (s *Service) Get(ctx context.Context, c Caller, id string) (*domain.CeremonyRequest, error) {
	rec, err := s.cfg.Store.GetCeremony(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.MayRead(rec.Request) {
		return nil, fmt.Errorf("%w: ceremony", domain.ErrNotFound)
	}
	if rec.Open() && !s.cfg.Now().Before(rec.Request.Binding.ExpiresAt) {
		if rec, err = s.update(ctx, id, "", func(*domain.CeremonyRecord, *domain.CeremonyFacts, time.Time) error { return nil }); err != nil {
			return nil, err
		}
	}
	return rec.Request, nil
}

// List returns one page of the requests that the caller may read.
func (s *Service) List(ctx context.Context, c Caller, f domain.CeremonyFilter) ([]*domain.CeremonyRequest, error) {
	if err := s.Expire(ctx); err != nil {
		return nil, err
	}
	f.All, f.Issuer, f.Subject = c.ReadAll, c.Issuer, c.Subject
	if c.Service {
		f.Service = c.Subject
	}
	list, err := s.cfg.Store.ListCeremonies(ctx, f)
	if err != nil {
		return nil, err
	}
	out := make([]*domain.CeremonyRequest, 0, len(list))
	for _, rec := range list {
		if c.MayRead(rec.Request) {
			out = append(out, rec.Request)
		}
	}
	return out, nil
}

// ErrNotParty means that the caller may read a request but not cancel it.
var ErrNotParty = fmt.Errorf("%w: only the requester and the operator may cancel a ceremony", domain.ErrPermissionDenied)

// CheckCancel refuses a caller who may not cancel the request, before the body
// is looked at.
func (s *Service) CheckCancel(ctx context.Context, c Caller, id string) error {
	r, err := s.Get(ctx, c, id)
	if err != nil {
		return err
	}
	if !c.requested(r) && !c.operates(r) {
		return ErrNotParty
	}
	return nil
}

// Cancel ends a request that nobody claimed yet.
func (s *Service) Cancel(ctx context.Context, c Caller, id string, req *flowv1.CancelCeremonyRequest) (*domain.CeremonyRequest, error) {
	if err := s.CheckCancel(ctx, c, id); err != nil {
		return nil, err
	}
	if req.GetRequestId() == "" {
		return nil, malformed("request_id")
	}
	if req.GetRequestId() != id {
		return nil, refuse(errBinding)
	}
	rec, err := s.update(ctx, id, "", func(rec *domain.CeremonyRecord, _ *domain.CeremonyFacts, now time.Time) error {
		if rec.Request.State != pending {
			return refuse(errClaim)
		}
		move(rec, cancelled, errCancelled, c.actor(), now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec.Request, nil
}

// CheckService refuses everyone but the bound delivery service with the right
// that names this capability, before the body is looked at.
func (s *Service) CheckService(ctx context.Context, c Caller, id string) error {
	if !c.Deliver || !c.Service {
		return refuse(errService) // also for a request that doesn't exist
	}
	rec, err := s.cfg.Store.GetCeremony(ctx, id)
	if err != nil {
		return err
	}
	if !c.delivers(rec.Request) {
		return refuse(errService)
	}
	return nil
}

// Claim gives the one winning claim to the bound delivery service.
func (s *Service) Claim(ctx context.Context, c Caller, id string, req *flowv1.ClaimCeremonyRequest) (*domain.CeremonyRequest, error) {
	if err := s.CheckService(ctx, c, id); err != nil {
		return nil, err
	}
	if err := checkClaim(req); err != nil {
		return nil, err
	}
	check := func(rec *domain.CeremonyRecord) error {
		r := rec.Request
		b := &r.Binding
		switch {
		case !c.delivers(r):
			return refuse(errService)
		case req.GetOperatorIssuer() != b.OperatorIssuer || req.GetOperatorSubject() != b.OperatorSubject:
			return refuse(errOperator)
		case req.GetRequestId() != id || req.GetSubjectDigest() != r.SubjectDigest || req.GetCeremonyOriginId() != b.CeremonyOriginID ||
			req.GetCeremonyRegistrationRevision() != b.CeremonyRegistrationRevision:
			return refuse(errBinding)
		case rec.EndCode == errExpired:
			return refuse(errExpired)
		case r.State != pending:
			return refuse(errClaim)
		}
		return nil
	}
	// Refuse what no registration can change, before asking Pylon.
	if _, err := s.update(ctx, id, "", func(rec *domain.CeremonyRecord, _ *domain.CeremonyFacts, _ time.Time) error { return check(rec) }); err != nil {
		return nil, err
	}
	l, err := s.read(ctx, req.GetCeremonyOriginId(), req.GetOperatorIssuer(), req.GetOperatorSubject())
	if err != nil {
		return nil, err
	}
	rec, err := s.update(ctx, id, "", func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts, now time.Time) error {
		if err := check(rec); err != nil {
			return err
		}
		if code := current(&rec.Request.Binding, f, l); code != none {
			end(rec, code, now)
			return refuse(code)
		}
		if req.GetOrigin() != l.origin.GetOrigin() || req.GetRpId() != l.origin.GetRpId() {
			return refuse(errOrigin)
		}
		rec.Request.Claim = &domain.CeremonyClaim{ClaimID: req.GetClaimId(), ClaimedAt: now}
		move(rec, inProgress, none, c.actor(), now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec.Request, nil
}

// Receipt records what the delivery service reports.
func (s *Service) Receipt(ctx context.Context, c Caller, id string, req *flowv1.RecordCeremonyReceiptRequest) (*domain.CeremonyRequest, error) {
	if err := s.CheckService(ctx, c, id); err != nil {
		return nil, err
	}
	if err := checkReceipt(req); err != nil {
		return nil, err
	}
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(req)
	if err != nil {
		return nil, err
	}
	// Only digests are kept: the key is the caller's own text.
	key, body := digest([]byte(req.GetIdempotencyKey())), digest(raw)
	outcome, code := domain.CeremonyState(req.GetOutcome()), domain.CeremonyErrorCode(req.GetErrorCode())
	replay := false
	check := func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
		r := rec.Request
		b := &r.Binding
		switch {
		case !c.delivers(r):
			return refuse(errService)
		case rec.ReceiptKey == key && rec.ReceiptBody == body:
			replay = true
			return nil
		case rec.ReceiptKey != "" || f.ReceiptKeyOwner != "":
			return refuse(errReplay)
		case req.GetRequestId() != id || req.GetSubjectDigest() != r.SubjectDigest || req.GetRecipientId() != b.RecipientID,
			outcome == ready && req.GetInstalledRevision() != b.SourceRevisionDigest:
			return refuse(errBinding)
		case rec.EndCode == errExpired:
			return refuse(errExpired)
		case !rec.Open(), req.GetClaimId() != claimID(r), r.State == pending && outcome != failed:
			return refuse(errClaim)
		}
		return nil
	}
	var l live
	if outcome == ready {
		rec, err := s.update(ctx, id, key, func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts, _ time.Time) error { return check(rec, f) })
		if err != nil {
			return nil, err
		}
		if replay {
			return rec.Request, nil
		}
		b := &rec.Request.Binding
		if l, err = s.read(ctx, b.CeremonyOriginID, b.OperatorIssuer, b.OperatorSubject); err != nil {
			return nil, err
		}
	}
	rec, err := s.update(ctx, id, key, func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts, now time.Time) error {
		if err := check(rec, f); err != nil || replay {
			return err
		}
		r := rec.Request
		if outcome == ready {
			if stale := current(&r.Binding, f, l); stale != none {
				end(rec, stale, now)
				return refuse(stale)
			}
			// The state itself unblocks the gate: see Store.CeremonyGateReady.
			rec.GatePending = r.Binding.LinkedWorkItemID != ""
		}
		rec.ReceiptKey, rec.ReceiptBody = key, body
		r.Receipt = &domain.CeremonyReceipt{RequestID: id, ClaimID: req.GetClaimId(), SubjectDigest: r.SubjectDigest, Outcome: outcome,
			ErrorCode: code, RecipientID: req.GetRecipientId(), InstalledRevision: req.GetInstalledRevision(), RecordedAt: now}
		move(rec, outcome, code, c.actor(), now)
		return nil
	})
	if errors.Is(err, domain.ErrCeremonyExists) {
		return nil, refuse(errReplay) // the key went to another request meanwhile
	}
	if err != nil {
		return nil, err
	}
	if rec.GatePending && !replay {
		s.advance(context.WithoutCancel(ctx), rec)
	}
	return rec.Request, nil
}

// advance moves the linked item if nothing else is missing at its gate. Run tries
// again after an error.
func (s *Service) advance(ctx context.Context, rec *domain.CeremonyRecord) {
	b := &rec.Request.Binding
	if s.cfg.Advance == nil {
		return
	}
	if err := s.cfg.Advance(ctx, b.LinkedWorkItemID, b.LinkedGateStepID); err != nil {
		log.Warn("the ceremony is ready, but its work item didn't move", "work_item", b.LinkedWorkItemID, "request", b.RequestID, "err", err)
		if s.cfg.Now().Sub(rec.Request.UpdatedAt) < gateRetry {
			return
		}
	}
	if err := s.cfg.Store.ClearCeremonyGate(ctx, b.RequestID); err != nil {
		log.Warn("could not note that the item of a ceremony moved", "request", b.RequestID, "err", err)
	}
}

// Expire ends every open request whose time ran out.
func (s *Service) Expire(ctx context.Context) error {
	ids, err := s.cfg.Store.ListDueCeremonies(ctx, s.cfg.Now())
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.update(ctx, id, "", func(*domain.CeremonyRecord, *domain.CeremonyFacts, time.Time) error { return nil }); err != nil {
			return err
		}
	}
	return nil
}

// Sweep ends what ran out of time and moves the items that a READY ceremony left
// behind.
func (s *Service) Sweep(ctx context.Context) error {
	if err := s.Expire(ctx); err != nil {
		return err
	}
	list, err := s.cfg.Store.ListCeremonyGates(ctx)
	if err != nil {
		return err
	}
	for _, rec := range list {
		s.advance(ctx, rec)
	}
	return nil
}

// Run sweeps until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(SweepInterval)
	defer t.Stop()
	for {
		if err := s.Sweep(ctx); err != nil && ctx.Err() == nil {
			log.Warn("sweep ceremonies", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// GateResolver makes the subject of a gate that waits for a ceremony. All params
// but the gate's revision come from the template and are required.
type GateResolver struct{}

// ResolveGateSubject implements domain.GateSubjectResolver.
func (GateResolver) ResolveGateSubject(_ context.Context, req domain.GateSubjectRequest) (*domain.GateSubject, error) {
	g := &domain.GateSubject{Ref: req.Params[domain.CeremonyGateSource], Action: map[string]string{}}
	for _, p := range [][2]string{
		{domain.CeremonyGateAction, "Action"}, {domain.CeremonyGateNode, "Node"}, {domain.CeremonyGateReceiver, "Recipient"},
		{domain.CeremonyGateSource, "Source revision"}, {domain.CeremonyGateOrigin, "Ceremony origin"}, {domain.CeremonyGateService, "Delivery service"},
		{domain.CeremonyGateIssuer, "Operator's sign-in issuer"}, {domain.CeremonyGateSubject, "Operator"},
	} {
		v := req.Params[p[0]]
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("%w: a gate for a hardware-key ceremony needs %s", domain.ErrGateSubjectRefused, p[0])
		}
		g.Action[p[0]] = v
		g.Details = append(g.Details, domain.GateSubjectDetail{Key: p[0], Label: p[1], Value: v})
	}
	if len(req.Params) != len(g.Action) {
		return nil, fmt.Errorf("%w: a gate for a hardware-key ceremony has a param that Flow doesn't know", domain.ErrGateSubjectRefused)
	}
	if !domain.CeremonyName.MatchString(g.Action[domain.CeremonyGateAction]) {
		return nil, fmt.Errorf("%w: the action of a ceremony is a lowercase name", domain.ErrGateSubjectRefused)
	}
	rev := "sha256:" + randomHex(32)
	g.Action[domain.CeremonyGateRevision] = rev
	g.Details = append(g.Details, domain.GateSubjectDetail{Key: domain.CeremonyGateRevision, Label: "Gate revision", Value: rev})
	return g, nil
}
