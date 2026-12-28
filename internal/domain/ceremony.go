// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Audit events of hardware-key ceremonies (workfort.flow.v1/ceremony.proto). The
// payload has the binding's names and the state, never what a caller chose
// freely.
const (
	AuditEventCeremonyCreated  AuditEventType = "ceremony_created"
	AuditEventCeremonyClaimed  AuditEventType = "ceremony_claimed"
	AuditEventCeremonyReady    AuditEventType = "ceremony_ready"
	AuditEventCeremonyEnded    AuditEventType = "ceremony_ended"
	AuditEventCeremonyRegistry AuditEventType = "ceremony_registry_changed"
)

// GateKindCeremony is the GateSubjectConfig.Kind of a gate that waits for a
// hardware-key ceremony. Its saved subject is what the gate expects. Approvals
// alone never open such a gate: it also needs a READY ceremony for this visit.
const GateKindCeremony = "hardware_key_ceremony"

// Action inputs of a GateKindCeremony subject.
const (
	CeremonyGateAction   = "action"
	CeremonyGateNode     = "target_node_id"
	CeremonyGateReceiver = "recipient_id"
	CeremonyGateSource   = "source_revision_digest"
	CeremonyGateOrigin   = "ceremony_origin_id"
	CeremonyGateService  = "delivery_service_id"
	CeremonyGateIssuer   = "operator_issuer"
	CeremonyGateSubject  = "operator_subject"
	// CeremonyGateRevision is new each time an item enters the gate.
	CeremonyGateRevision = "gate_revision"
)

// CeremonyPerson names a person exactly as their sign-in does.
type CeremonyPerson struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
}

// CeremonyRecipient is a registered recipient of ceremony actions.
type CeremonyRecipient struct {
	TargetNodeID      string `json:"target_node_id"`
	RecipientID       string `json:"recipient_id"`
	KeyFingerprint    string `json:"key_fingerprint"`
	DeliveryServiceID string `json:"delivery_service_id"`
}

// CeremonyAction allows one action at one recipient: at these origins, confirmed
// by these operators.
type CeremonyAction struct {
	Action       string           `json:"action"`
	TargetNodeID string           `json:"target_node_id"`
	RecipientID  string           `json:"recipient_id"`
	OriginIDs    []string         `json:"ceremony_origin_ids"`
	Operators    []CeremonyPerson `json:"operators"`
}

// CeremonyRegistry is what Flow trusts about ceremonies. Without an entry
// nothing is allowed. No API changes it, only "flow admin ceremonies import".
type CeremonyRegistry struct {
	Recipients []CeremonyRecipient `json:"recipients"`
	Actions    []CeremonyAction    `json:"actions"`
}

// CeremonyName is the form of an open lowercase action name.
var CeremonyName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)

// Validate refuses entries that are incomplete, repeated or name an
// unregistered recipient.
func (r *CeremonyRegistry) Validate() error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: ceremony registry: "+format, append([]any{ErrValidation}, args...)...)
	}
	blank := func(vals ...string) bool {
		return slices.ContainsFunc(vals, func(v string) bool { return v == "" || v != strings.TrimSpace(v) })
	}
	seen := map[[2]string]bool{}
	for i, c := range r.Recipients {
		k := [2]string{c.TargetNodeID, c.RecipientID}
		if blank(c.TargetNodeID, c.RecipientID, c.KeyFingerprint, c.DeliveryServiceID) {
			return bad("recipients[%d] needs target_node_id, recipient_id, key_fingerprint and delivery_service_id", i)
		}
		if seen[k] {
			return bad("recipients[%d] is there twice", i)
		}
		seen[k] = true
	}
	actions := map[[3]string]bool{}
	for i, a := range r.Actions {
		k := [3]string{a.Action, a.TargetNodeID, a.RecipientID}
		switch {
		case !CeremonyName.MatchString(a.Action):
			return bad("actions[%d]: %q is not a lowercase name", i, a.Action)
		case actions[k]:
			return bad("actions[%d] is there twice", i)
		case !seen[[2]string{a.TargetNodeID, a.RecipientID}]:
			return bad("actions[%d] names a recipient that is not registered", i)
		case len(a.OriginIDs) == 0 || blank(a.OriginIDs...):
			return bad("actions[%d] needs ceremony_origin_ids", i)
		case len(a.Operators) == 0 || slices.ContainsFunc(a.Operators, func(p CeremonyPerson) bool { return p.Issuer == "" || p.Subject == "" }):
			return bad("actions[%d] needs operators with issuer and subject", i)
		}
		actions[k] = true
	}
	return nil
}

// Recipient returns the registered recipient, or nil.
func (r *CeremonyRegistry) Recipient(nodeID, recipientID string) *CeremonyRecipient {
	i := slices.IndexFunc(r.Recipients, func(c CeremonyRecipient) bool { return c.TargetNodeID == nodeID && c.RecipientID == recipientID })
	if i < 0 {
		return nil
	}
	return &r.Recipients[i]
}

// Action returns what is allowed for the action at the recipient, or nil.
func (r *CeremonyRegistry) Action(action, nodeID, recipientID string) *CeremonyAction {
	i := slices.IndexFunc(r.Actions, func(a CeremonyAction) bool {
		return a.Action == action && a.TargetNodeID == nodeID && a.RecipientID == recipientID
	})
	if i < 0 {
		return nil
	}
	return &r.Actions[i]
}

// CeremonyState is where a ceremony is. The numbers are stored: they are those of
// workfort.flow.v1.CeremonyState.
type CeremonyState int32

// States of a ceremony.
const (
	CeremonyStateUnspecified CeremonyState = iota
	CeremonyStatePending
	CeremonyStateInProgress
	CeremonyStateReady
	CeremonyStateFailed
	CeremonyStateExpired
	CeremonyStateCancelled
	CeremonyStateUnknownOutcome
)

// CeremonyErrorCode is why a ceremony ended or a call was refused. The numbers
// are stored: they are those of workfort.flow.v1.CeremonyErrorCode.
type CeremonyErrorCode int32

// Codes of a ceremony.
const (
	CeremonyErrorNone CeremonyErrorCode = iota
	CeremonyErrorPRFUnsupported
	CeremonyErrorCancelled
	CeremonyErrorWrongKey
	CeremonyErrorExpired
	CeremonyErrorBindingMismatch
	CeremonyErrorOriginMismatch
	CeremonyErrorReplayRejected
	CeremonyErrorRecipientUnready
	CeremonyErrorClaimConflict
	CeremonyErrorStaleRegistration
	CeremonyErrorUnauthorizedService
	CeremonyErrorUnauthorizedOperator
	CeremonyErrorDeliveryFailed
	CeremonyErrorUnknownOutcome
)

// CeremonyBinding is what exactly a ceremony is for. It never changes.
type CeremonyBinding struct {
	FortID                       string
	RequestID                    string
	CeremonyOriginID             string
	CeremonyRegistrationRevision int64
	DeliveryServiceID            string
	TargetNodeID                 string
	RecipientID                  string
	RecipientKeyFingerprint      string
	Action                       string
	SourceRevisionDigest         string
	OperatorIssuer               string
	OperatorSubject              string
	// ExpiresAt has whole seconds.
	ExpiresAt          time.Time
	LinkedWorkItemID   string
	LinkedGateStepID   string
	LinkedGateRevision string
}

// CeremonyRequester is who asked for a ceremony. Issuer is empty for a client
// certificate or a key.
type CeremonyRequester struct {
	ID, Username, Kind, Subject, Issuer string
}

// CeremonyHandoff tells the operator's browser where to go. Only a pending
// ceremony has one.
type CeremonyHandoff struct {
	TransactionID                string
	CeremonyOriginID             string
	CeremonyRegistrationRevision int64
}

// CeremonyClaim is the winning claim of the delivery service.
type CeremonyClaim struct {
	ClaimID   string
	ClaimedAt time.Time
}

// CeremonyReceipt is what the delivery service reported.
type CeremonyReceipt struct {
	RequestID         string
	ClaimID           string
	SubjectDigest     string
	Outcome           CeremonyState
	ErrorCode         CeremonyErrorCode
	RecipientID       string
	InstalledRevision string
	RecordedAt        time.Time
}

// CeremonyRequest is a ceremony as its parties see it.
type CeremonyRequest struct {
	Binding       CeremonyBinding
	SubjectDigest string
	State         CeremonyState
	ErrorCode     CeremonyErrorCode
	Requester     CeremonyRequester
	Handoff       *CeremonyHandoff
	Claim         *CeremonyClaim
	Receipt       *CeremonyReceipt
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Clone returns a copy that shares nothing with r.
func (r *CeremonyRequest) Clone() *CeremonyRequest {
	out := *r
	if r.Handoff != nil {
		v := *r.Handoff
		out.Handoff = &v
	}
	if r.Claim != nil {
		v := *r.Claim
		out.Claim = &v
	}
	if r.Receipt != nil {
		v := *r.Receipt
		out.Receipt = &v
	}
	return &out
}

// CeremonyRecord is a stored ceremony.
type CeremonyRecord struct {
	Request *CeremonyRequest
	// EndCode is why Flow itself ended the ceremony. It can differ from the
	// request's error_code, which is always UNKNOWN_OUTCOME after a claim.
	EndCode CeremonyErrorCode
	// ReceiptKey and ReceiptBody are digests of the recorded receipt's
	// idempotency key and of the whole receipt.
	ReceiptKey  string
	ReceiptBody string
	// GatePending is set from READY until Flow tried to move the linked item.
	GatePending bool
	// Audit is stored in the same transaction as a change.
	Audit *AuditEvent
}

// Open reports whether the ceremony can still change.
func (r *CeremonyRecord) Open() bool {
	return r.Request.State == CeremonyStatePending || r.Request.State == CeremonyStateInProgress
}

// CeremonyFacts is what Flow's own records say in the transaction that decides
// on a ceremony. None of it can change before that transaction ends.
type CeremonyFacts struct {
	Registry *CeremonyRegistry
	// Gate is the saved subject of the linked gate, or nil if the item is not at
	// that gate now or has none.
	Gate *GateSubject
	// ReceiptKeyOwner is the request whose receipt already has the idempotency
	// key asked about, from the same delivery service, or empty.
	ReceiptKeyOwner string
}

// CeremonyFilter selects ceremonies: all, or those that the caller takes part in.
type CeremonyFilter struct {
	All bool
	// Issuer and Subject name the caller as requester, and as operator if Issuer
	// is set.
	Issuer, Subject string
	// Service names the caller as delivery service, or is empty.
	Service string
	State   CeremonyState
	// Before continues after the last ceremony of the page before.
	BeforeCreated int64
	BeforeID      string
	Limit         int
}

// CeremonyStore keeps hardware-key ceremonies and what they may do.
type CeremonyStore interface {
	// CreateCeremony stores rec if check, which runs in the same transaction,
	// allows it.
	CreateCeremony(ctx context.Context, rec *CeremonyRecord, check func(*CeremonyFacts) error) error
	// UpdateCeremony locks the ceremony and runs decide. What decide changed is
	// stored also when it returns an error, which UpdateCeremony then returns.
	// changed reports whether something was stored.
	UpdateCeremony(ctx context.Context, id, receiptKey string, decide func(*CeremonyRecord, *CeremonyFacts) error) (rec *CeremonyRecord, changed bool, err error)
	GetCeremony(ctx context.Context, id string) (*CeremonyRecord, error)
	// ListCeremonies returns the newest first.
	ListCeremonies(ctx context.Context, f CeremonyFilter) ([]*CeremonyRecord, error)
	// ListDueCeremonies returns the IDs of open ceremonies whose time ran out.
	ListDueCeremonies(ctx context.Context, now time.Time) ([]string, error)
	// ListCeremonyGates returns the ceremonies with GatePending.
	ListCeremonyGates(ctx context.Context) ([]*CeremonyRecord, error)
	ClearCeremonyGate(ctx context.Context, id string) error
	// CountCeremoniesFor counts the pending ceremonies that wait for a person.
	CountCeremoniesFor(ctx context.Context, issuer, subject string, now time.Time) (int, error)
	// CeremonyGateReady reports whether a ceremony for this visit to the gate is
	// READY.
	CeremonyGateReady(ctx context.Context, workItemID, stepID, gateRevision string) (bool, error)
	GetCeremonyRegistry(ctx context.Context) (*CeremonyRegistry, error)
	SetCeremonyRegistry(ctx context.Context, r *CeremonyRegistry, audit *AuditEvent) error
}

// ErrCeremonyExists means that a ceremony or receipt key is already taken.
var ErrCeremonyExists = errors.New("ceremony or receipt key already used")

// CeremonyCanonical is the canonical form of b that its subject digest covers,
// as ceremony.proto defines it ("Subject digest").
func CeremonyCanonical(b *CeremonyBinding) []byte {
	var expires int64
	if !b.ExpiresAt.IsZero() {
		expires = b.ExpiresAt.Unix()
	}
	out := []byte{}
	// "v1" covers these 16 fields, by their numbers. A later one needs a new
	// version.
	for _, v := range []string{
		"workfort.flow.ceremony-binding.v1",
		b.FortID, b.RequestID, b.CeremonyOriginID, strconv.FormatInt(b.CeremonyRegistrationRevision, 10),
		b.DeliveryServiceID, b.TargetNodeID, b.RecipientID, b.RecipientKeyFingerprint,
		b.Action, b.SourceRevisionDigest, b.OperatorIssuer, b.OperatorSubject,
		strconv.FormatInt(expires, 10), b.LinkedWorkItemID, b.LinkedGateStepID, b.LinkedGateRevision,
	} {
		out = fmt.Appendf(out, "%d:%s\n", len(v), v)
	}
	return out
}

// CeremonyDigest is the versioned subject digest of b. It binds a request to its
// content and authenticates nobody.
func CeremonyDigest(b *CeremonyBinding) string {
	sum := sha256.Sum256(CeremonyCanonical(b))
	return "v1:sha256:" + hex.EncodeToString(sum[:])
}
