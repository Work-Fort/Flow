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

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	pylonv1 "github.com/Work-Fort/Proto/gen/go/workfort/pylon/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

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
	pending    = flowv1.CeremonyState_CEREMONY_STATE_PENDING
	inProgress = flowv1.CeremonyState_CEREMONY_STATE_IN_PROGRESS
	ready      = flowv1.CeremonyState_CEREMONY_STATE_READY
	failed     = flowv1.CeremonyState_CEREMONY_STATE_FAILED
	expired    = flowv1.CeremonyState_CEREMONY_STATE_EXPIRED
	cancelled  = flowv1.CeremonyState_CEREMONY_STATE_CANCELLED
	unknown    = flowv1.CeremonyState_CEREMONY_STATE_UNKNOWN_OUTCOME
)

const (
	none         = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_UNSPECIFIED
	errPRF       = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_PRF_UNSUPPORTED
	errCancelled = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_CANCELLED
	errWrongKey  = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_WRONG_KEY
	errExpired   = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_EXPIRED
	errBinding   = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_BINDING_MISMATCH
	errOrigin    = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_ORIGIN_MISMATCH
	errReplay    = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_REPLAY_REJECTED
	errUnready   = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_RECIPIENT_UNREADY
	errClaim     = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_CLAIM_CONFLICT
	errStale     = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_STALE_REGISTRATION
	errService   = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_UNAUTHORIZED_SERVICE
	errOperator  = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_UNAUTHORIZED_OPERATOR
	errDelivery  = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_DELIVERY_FAILED
	errUnknown   = flowv1.CeremonyErrorCode_CEREMONY_ERROR_CODE_UNKNOWN_OUTCOME
)

// Refused is a call that the contract refuses with a code.
type Refused struct{ Code flowv1.CeremonyErrorCode }

func (e *Refused) Error() string { return "ceremony refused: " + e.Code.String() }

func refuse(code flowv1.CeremonyErrorCode) error { return &Refused{Code: code} }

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

func (c Caller) requested(r *flowv1.CeremonyRequest) bool {
	q := r.GetRequester()
	return c.Subject != "" && c.Issuer == q.GetIssuer() && c.Subject == q.GetSubject()
}

func (c Caller) operates(r *flowv1.CeremonyRequest) bool {
	return c.person(r.GetBinding().GetOperatorIssuer(), r.GetBinding().GetOperatorSubject())
}

func (c Caller) delivers(r *flowv1.CeremonyRequest) bool {
	return c.Service && c.Subject != "" && c.Subject == r.GetBinding().GetDeliveryServiceId()
}

// MayRead is the one rule for reads, lists, counts and stream frames.
func (c Caller) MayRead(r *flowv1.CeremonyRequest) bool {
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
	Publish func(*flowv1.CeremonyRequest)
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

func digest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func (s *Service) publish(r *flowv1.CeremonyRequest) {
	if s.cfg.Publish != nil {
		s.cfg.Publish(proto.Clone(r).(*flowv1.CeremonyRequest))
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
func current(b *flowv1.CeremonyBinding, f *domain.CeremonyFacts, l live) flowv1.CeremonyErrorCode {
	rcp := f.Registry.Recipient(b.GetTargetNodeId(), b.GetRecipientId())
	switch {
	case l.origin == nil || l.origin.GetRevision() != b.GetCeremonyRegistrationRevision(),
		rcp == nil || rcp.KeyFingerprint != b.GetRecipientKeyFingerprint() || rcp.DeliveryServiceID != b.GetDeliveryServiceId():
		return errStale
	case !l.operator:
		return errOperator
	}
	if b.GetLinkedWorkItemId() != "" {
		g := f.Gate
		if g == nil || g.Kind != domain.GateKindCeremony || g.Digest != g.ComputeDigest() ||
			g.Action[domain.CeremonyGateRevision] != b.GetLinkedGateRevision() ||
			g.Action[domain.CeremonyGateAction] != b.GetAction() ||
			g.Action[domain.CeremonyGateNode] != b.GetTargetNodeId() ||
			g.Action[domain.CeremonyGateReceiver] != b.GetRecipientId() ||
			g.Action[domain.CeremonyGateSource] != b.GetSourceRevisionDigest() ||
			g.Action[domain.CeremonyGateService] != b.GetDeliveryServiceId() {
			return errBinding
		}
		if g.Action[domain.CeremonyGateOrigin] != b.GetCeremonyOriginId() {
			return errOrigin
		}
		if g.Action[domain.CeremonyGateIssuer] != b.GetOperatorIssuer() || g.Action[domain.CeremonyGateSubject] != b.GetOperatorSubject() {
			return errOperator
		}
	}
	allowed := f.Registry.Action(b.GetAction(), b.GetTargetNodeId(), b.GetRecipientId())
	switch {
	case allowed == nil:
		return errBinding
	case !slices.Contains(allowed.OriginIDs, b.GetCeremonyOriginId()):
		return errOrigin
	case !slices.Contains(allowed.Operators, domain.CeremonyPerson{Issuer: b.GetOperatorIssuer(), Subject: b.GetOperatorSubject()}):
		return errOperator
	}
	return none
}

// Create stores a new request and answers with its handoff. The caller has the
// right to ask, and the right to link the gate if req names one.
func (s *Service) Create(ctx context.Context, c Caller, req *flowv1.CreateCeremonyRequest) (*flowv1.CeremonyRequest, error) {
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
	b := &flowv1.CeremonyBinding{
		FortId: s.cfg.FortID, RequestId: s.cfg.NewID(),
		CeremonyOriginId: req.GetCeremonyOriginId(), CeremonyRegistrationRevision: l.origin.GetRevision(),
		DeliveryServiceId: rcp.DeliveryServiceID, TargetNodeId: rcp.TargetNodeID, RecipientId: rcp.RecipientID,
		RecipientKeyFingerprint: rcp.KeyFingerprint, Action: req.GetAction(), SourceRevisionDigest: req.GetSourceRevisionDigest(),
		OperatorIssuer: req.GetOperatorIssuer(), OperatorSubject: req.GetOperatorSubject(),
		ExpiresAt:        &timestamppb.Timestamp{Seconds: now.Add(ttl).Unix()},
		LinkedWorkItemId: req.GetLinkedWorkItemId(), LinkedGateStepId: req.GetLinkedGateStepId(), LinkedGateRevision: req.GetLinkedGateRevision(),
	}
	r := &flowv1.CeremonyRequest{Binding: b, SubjectDigest: domain.CeremonyDigest(b), State: pending,
		Requester: &commonv1.ActorRef{Id: c.Subject, Subject: c.Subject, Username: c.Username, Kind: c.Kind},
		Handoff: &flowv1.CeremonyHandoff{TransactionId: b.RequestId, CeremonyOriginId: b.CeremonyOriginId,
			CeremonyRegistrationRevision: b.CeremonyRegistrationRevision},
		CreatedAt: timestamppb.New(now), UpdatedAt: timestamppb.New(now)}
	if c.Issuer != "" {
		r.Requester.Issuer = proto.String(c.Issuer)
	}
	rec := &domain.CeremonyRecord{Request: r, Audit: auditEvent(domain.AuditEventCeremonyCreated, c.actor(), r, none, now)}
	err = s.cfg.Store.CreateCeremony(ctx, rec, func(f *domain.CeremonyFacts) error {
		if code := current(b, f, l); code != none {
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
func auditEvent(typ domain.AuditEventType, actor string, r *flowv1.CeremonyRequest, end flowv1.CeremonyErrorCode, at time.Time) *domain.AuditEvent {
	b := r.GetBinding()
	m := map[string]any{
		"request_id": b.GetRequestId(), "state": r.GetState().String(), "subject_digest": r.GetSubjectDigest(), "action": b.GetAction(),
		"target_node_id": b.GetTargetNodeId(), "recipient_id": b.GetRecipientId(), "delivery_service_id": b.GetDeliveryServiceId(),
		"ceremony_origin_id": b.GetCeremonyOriginId(), "ceremony_registration_revision": b.GetCeremonyRegistrationRevision(),
		"operator_issuer": b.GetOperatorIssuer(), "operator_subject": b.GetOperatorSubject(),
	}
	if r.GetErrorCode() != none {
		m["error_code"] = r.GetErrorCode().String()
	}
	if end != none {
		m["ended_by"] = end.String()
	}
	if b.GetLinkedWorkItemId() != "" {
		m["work_item_id"], m["step_id"] = b.GetLinkedWorkItemId(), b.GetLinkedGateStepId()
	}
	payload, _ := json.Marshal(m) // strings and numbers only
	return &domain.AuditEvent{Type: typ, AgentID: actor, OccurredAt: at, Payload: payload}
}

// move changes the state of rec.
func move(rec *domain.CeremonyRecord, to flowv1.CeremonyState, code flowv1.CeremonyErrorCode, actor string, now time.Time) {
	r := rec.Request
	r.State, r.ErrorCode, r.Handoff, r.UpdatedAt = to, code, nil, timestamppb.New(now)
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
func end(rec *domain.CeremonyRecord, code flowv1.CeremonyErrorCode, now time.Time) {
	rec.EndCode = code
	switch {
	case rec.Request.GetState() == inProgress:
		move(rec, unknown, errUnknown, "system:ceremony", now)
	case code == errExpired:
		move(rec, expired, errExpired, "system:ceremony", now)
	default:
		move(rec, failed, code, "system:ceremony", now)
	}
}

// expire ends rec if its time ran out.
func expire(rec *domain.CeremonyRecord, now time.Time) {
	if rec.Open() && !now.Before(rec.Request.GetBinding().GetExpiresAt().AsTime()) {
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
func (s *Service) Get(ctx context.Context, c Caller, id string) (*flowv1.CeremonyRequest, error) {
	rec, err := s.cfg.Store.GetCeremony(ctx, id)
	if err != nil {
		return nil, err
	}
	if !c.MayRead(rec.Request) {
		return nil, fmt.Errorf("%w: ceremony", domain.ErrNotFound)
	}
	if rec.Open() && !s.cfg.Now().Before(rec.Request.GetBinding().GetExpiresAt().AsTime()) {
		if rec, err = s.update(ctx, id, "", func(*domain.CeremonyRecord, *domain.CeremonyFacts, time.Time) error { return nil }); err != nil {
			return nil, err
		}
	}
	return rec.Request, nil
}

// List returns one page of the requests that the caller may read.
func (s *Service) List(ctx context.Context, c Caller, f domain.CeremonyFilter) ([]*flowv1.CeremonyRequest, error) {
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
	out := make([]*flowv1.CeremonyRequest, 0, len(list))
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
func (s *Service) Cancel(ctx context.Context, c Caller, id string, req *flowv1.CancelCeremonyRequest) (*flowv1.CeremonyRequest, error) {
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
		if rec.Request.GetState() != pending {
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
func (s *Service) Claim(ctx context.Context, c Caller, id string, req *flowv1.ClaimCeremonyRequest) (*flowv1.CeremonyRequest, error) {
	if err := s.CheckService(ctx, c, id); err != nil {
		return nil, err
	}
	if err := checkClaim(req); err != nil {
		return nil, err
	}
	check := func(rec *domain.CeremonyRecord) error {
		r := rec.Request
		b := r.GetBinding()
		switch {
		case !c.delivers(r):
			return refuse(errService)
		case req.GetOperatorIssuer() != b.GetOperatorIssuer() || req.GetOperatorSubject() != b.GetOperatorSubject():
			return refuse(errOperator)
		case req.GetRequestId() != id || req.GetSubjectDigest() != r.GetSubjectDigest() || req.GetCeremonyOriginId() != b.GetCeremonyOriginId() ||
			req.GetCeremonyRegistrationRevision() != b.GetCeremonyRegistrationRevision():
			return refuse(errBinding)
		case rec.EndCode == errExpired:
			return refuse(errExpired)
		case r.GetState() != pending:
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
		if code := current(rec.Request.GetBinding(), f, l); code != none {
			end(rec, code, now)
			return refuse(code)
		}
		if req.GetOrigin() != l.origin.GetOrigin() || req.GetRpId() != l.origin.GetRpId() {
			return refuse(errOrigin)
		}
		rec.Request.Claim = &flowv1.CeremonyClaim{ClaimId: req.GetClaimId(), ClaimedAt: timestamppb.New(now)}
		move(rec, inProgress, none, c.actor(), now)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rec.Request, nil
}

// Receipt records what the delivery service reports.
func (s *Service) Receipt(ctx context.Context, c Caller, id string, req *flowv1.RecordCeremonyReceiptRequest) (*flowv1.CeremonyRequest, error) {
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
	replay := false
	check := func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts) error {
		r := rec.Request
		b := r.GetBinding()
		switch {
		case !c.delivers(r):
			return refuse(errService)
		case rec.ReceiptKey == key && rec.ReceiptBody == body:
			replay = true
			return nil
		case rec.ReceiptKey != "" || f.ReceiptKeyOwner != "":
			return refuse(errReplay)
		case req.GetRequestId() != id || req.GetSubjectDigest() != r.GetSubjectDigest() || req.GetRecipientId() != b.GetRecipientId(),
			req.GetOutcome() == ready && req.GetInstalledRevision() != b.GetSourceRevisionDigest():
			return refuse(errBinding)
		case rec.EndCode == errExpired:
			return refuse(errExpired)
		case !rec.Open(), req.GetClaimId() != r.GetClaim().GetClaimId(), r.GetState() == pending && req.GetOutcome() != failed:
			return refuse(errClaim)
		}
		return nil
	}
	var l live
	if req.GetOutcome() == ready {
		rec, err := s.update(ctx, id, key, func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts, _ time.Time) error { return check(rec, f) })
		if err != nil {
			return nil, err
		}
		if replay {
			return rec.Request, nil
		}
		b := rec.Request.GetBinding()
		if l, err = s.read(ctx, b.GetCeremonyOriginId(), b.GetOperatorIssuer(), b.GetOperatorSubject()); err != nil {
			return nil, err
		}
	}
	rec, err := s.update(ctx, id, key, func(rec *domain.CeremonyRecord, f *domain.CeremonyFacts, now time.Time) error {
		if err := check(rec, f); err != nil || replay {
			return err
		}
		r := rec.Request
		if req.GetOutcome() == ready {
			if code := current(r.GetBinding(), f, l); code != none {
				end(rec, code, now)
				return refuse(code)
			}
			// The state itself unblocks the gate: see Store.CeremonyGateReady.
			rec.GatePending = r.GetBinding().GetLinkedWorkItemId() != ""
		}
		rec.ReceiptKey, rec.ReceiptBody = key, body
		r.Receipt = &flowv1.CeremonyReceipt{RequestId: id, ClaimId: req.GetClaimId(), SubjectDigest: r.GetSubjectDigest(), Outcome: req.GetOutcome(),
			ErrorCode: req.GetErrorCode(), RecipientId: req.GetRecipientId(), InstalledRevision: req.GetInstalledRevision(), RecordedAt: timestamppb.New(now)}
		move(rec, req.GetOutcome(), req.GetErrorCode(), c.actor(), now)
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
	b := rec.Request.GetBinding()
	if s.cfg.Advance == nil {
		return
	}
	if err := s.cfg.Advance(ctx, b.GetLinkedWorkItemId(), b.GetLinkedGateStepId()); err != nil {
		log.Warn("the ceremony is ready, but its work item didn't move", "work_item", b.GetLinkedWorkItemId(), "request", b.GetRequestId(), "err", err)
		if s.cfg.Now().Sub(rec.Request.GetUpdatedAt().AsTime()) < gateRetry {
			return
		}
	}
	if err := s.cfg.Store.ClearCeremonyGate(ctx, b.GetRequestId()); err != nil {
		log.Warn("could not note that the item of a ceremony moved", "request", b.GetRequestId(), "err", err)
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
