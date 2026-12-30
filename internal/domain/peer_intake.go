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
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Peer intake (workfort.flow.v1/peer_intake.proto): another fort hands an issue,
// or the offer of a fix, to one instance. It is stored apart from work items, and
// nothing runs because of it until someone of this fort accepts it.

var (
	// ErrPeerIntakeConflict means that the handoff_id was used for another
	// payload, or for another fort.
	ErrPeerIntakeConflict = errors.New("the handoff_id was used for another submission")
	// ErrPeerIntakeDecided means that the intake was decided in another way.
	ErrPeerIntakeDecided = errors.New("the intake is already decided")
	// ErrPeerTemplateUnsupported means that the template of the instance can't
	// take a fix offer.
	ErrPeerTemplateUnsupported = errors.New("the workflow template can't take a fix offer")
	// ErrRevisionImportNotFound means that Combine has no such import.
	ErrRevisionImportNotFound = errors.New("combine has no such import in this repository")
	// ErrRevisionNotQuarantined means that the import is in another state.
	ErrRevisionNotQuarantined = errors.New("the import is not in quarantine")
	// ErrRevisionMismatch means that a bound item may not enter its gate or
	// publish: Combine now says something else than the binding, or the approval
	// is not for it.
	ErrRevisionMismatch = errors.New("the revision is not the accepted one")
	// ErrCombineUnavailable means that Combine can't be read now.
	ErrCombineUnavailable = errors.New("combine can't be read now")
)

// RevisionImportMismatchError names the fields of an import receipt that are not
// what the offer, the repository or a mapping says.
type RevisionImportMismatchError struct{ Fields []string }

func (e *RevisionImportMismatchError) Error() string {
	return "the import differs from the offer or this instance's configuration: " + strings.Join(e.Fields, ", ")
}

// Audit events of peer intakes.
const (
	AuditEventPeerIntakeReceived  AuditEventType = "peer_intake_received"
	AuditEventPeerIntakeAccepted  AuditEventType = "peer_intake_accepted"
	AuditEventPeerIntakeDeclined  AuditEventType = "peer_intake_declined"
	AuditEventPeerRevisionRefused AuditEventType = "peer_revision_refused"
)

// GateKindPeerRevision is the kind of approval subject for an accepted fix offer.
// Flow takes it from the item's binding, so its config has nothing but the kind.
const GateKindPeerRevision = "peer-revision"

// PeerIntakeKind is what a peer hands over. The values are those of the enum in
// Proto.
type PeerIntakeKind int32

const (
	PeerIntakeIssue    PeerIntakeKind = 1
	PeerIntakeFixOffer PeerIntakeKind = 2
)

// name is the name of the enum value in Proto, which the payload digest covers.
func (k PeerIntakeKind) name() string {
	switch k {
	case PeerIntakeIssue:
		return "PEER_INTAKE_KIND_ISSUE"
	case PeerIntakeFixOffer:
		return "PEER_INTAKE_KIND_FIX_OFFER"
	}
	return "PEER_INTAKE_KIND_UNSPECIFIED"
}

// PeerIntakeState is how far an intake got. The values are those of the enum in
// Proto.
type PeerIntakeState int32

const (
	PeerIntakePending    PeerIntakeState = 1
	PeerIntakeAccepted   PeerIntakeState = 2
	PeerIntakeInProgress PeerIntakeState = 3
	PeerIntakeInReview   PeerIntakeState = 4
	PeerIntakeResolved   PeerIntakeState = 5
	PeerIntakeDeclined   PeerIntakeState = 6
)

// PeerRevisionOffer is the revision that a peer says it offers.
type PeerRevisionOffer struct {
	OfferID      string `json:"offer_id"`
	SourceRepoID string `json:"source_repo_id"`
	TargetRepoID string `json:"target_repo_id"`
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	BundleSHA256 string `json:"bundle_sha256"`
}

// PeerSubmission is what a peer sends. All texts are untrusted.
type PeerSubmission struct {
	HandoffID string
	Kind      PeerIntakeKind
	Title     string
	Summary   string
	Severity  string
	SourceRef string
	Offer     *PeerRevisionOffer
}

var (
	peerID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	peerOpaque = regexp.MustCompile(`^[!-~]{1,200}$`)
	commitSHA1 = regexp.MustCompile(`^[0-9a-f]{40}$`)
	bareSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidPeerID reports whether id has the form of a handoff_id or import_id.
func ValidPeerID(id string) bool { return peerID.MatchString(id) }

// CommitSHA1 reports whether s is a full lowercase SHA-1 object ID.
func CommitSHA1(s string) bool { return commitSHA1.MatchString(s) }

// CleanPeerText reports whether s has no control characters (but line feeds and
// tabs, if multiline) and no bidirectional controls.
func CleanPeerText(s string, multiline bool) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	})
}

// Validate checks every rule for a submission. The error names the field, never
// its value.
func (p *PeerSubmission) Validate() error {
	bad := func(field string) error { return fmt.Errorf("%w: %s is not valid", ErrValidation, field) }
	switch {
	case !ValidPeerID(p.HandoffID):
		return bad("handoff_id")
	case strings.TrimSpace(p.Title) == "" || utf8.RuneCountInString(p.Title) > 200 || !CleanPeerText(p.Title, false):
		return bad("title")
	case len(p.Summary) > 16384 || !CleanPeerText(p.Summary, true):
		return bad("summary")
	case !slices.Contains([]string{"", "critical", "high", "normal", "low"}, p.Severity):
		return bad("severity")
	case utf8.RuneCountInString(p.SourceRef) > 200 || !CleanPeerText(p.SourceRef, false):
		return bad("source_ref")
	}
	o := p.Offer
	switch p.Kind {
	case PeerIntakeIssue:
		if o != nil {
			return bad("revision_offer")
		}
		return nil
	case PeerIntakeFixOffer:
	default:
		return bad("kind")
	}
	switch {
	case o == nil:
		return bad("revision_offer")
	case !peerOpaque.MatchString(o.OfferID):
		return bad("revision_offer.offer_id")
	case !peerOpaque.MatchString(o.SourceRepoID):
		return bad("revision_offer.source_repo_id")
	case !peerOpaque.MatchString(o.TargetRepoID):
		return bad("revision_offer.target_repo_id")
	case !CommitSHA1(o.BaseSHA):
		return bad("revision_offer.base_sha")
	case !CommitSHA1(o.HeadSHA) || o.HeadSHA == o.BaseSHA:
		return bad("revision_offer.head_sha")
	case !bareSHA256.MatchString(o.BundleSHA256):
		return bad("revision_offer.bundle_sha256")
	}
	return nil
}

// PayloadSHA256 is the digest of the canonical form of the submission. Each value
// is written as "<length in bytes>:<value>\n".
func (p *PeerSubmission) PayloadSHA256() string {
	o := PeerRevisionOffer{}
	if p.Offer != nil {
		o = *p.Offer
	}
	h := sha256.New()
	for _, v := range []string{
		"workfort.flow.peer-intake-payload.v1", p.HandoffID, p.Kind.name(), p.Title, p.Summary, p.Severity, p.SourceRef,
		o.OfferID, o.SourceRepoID, o.TargetRepoID, o.BaseSHA, o.HeadSHA, o.BundleSHA256,
	} {
		fmt.Fprintf(h, "%d:%s\n", len(v), v)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// PeerRevision is one exact imported revision, as a receipt of the local Combine
// says.
type PeerRevision struct {
	ImportID     string `json:"import_id"`
	OfferID      string `json:"offer_id"`
	SourceFortID string `json:"source_fort_id"`
	SourceRepoID string `json:"source_repo_id"`
	TargetFortID string `json:"target_fort_id"`
	TargetRepoID string `json:"target_repo_id"`
	// PeerPrincipal is this fort's identity at the Combine of the peer, never the
	// sender of the intake.
	PeerPrincipal string `json:"peer_principal"`
	BaseSHA       string `json:"base_sha"`
	HeadSHA       string `json:"head_sha"`
	HeadTreeSHA   string `json:"head_tree_sha"`
	BundleSHA256  string `json:"bundle_sha256"`
	QuarantineRef string `json:"quarantine_ref"`
}

// Subject is what an approval of the revision is for. The ref is the commit,
// never a branch or the quarantine ref.
func (r PeerRevision) Subject() *GateSubject {
	g := &GateSubject{Kind: GateKindPeerRevision, Ref: r.HeadSHA, Action: map[string]string{}}
	for _, d := range []GateSubjectDetail{
		{"import_id", "Import ID", r.ImportID},
		{"offer_id", "Offer ID", r.OfferID},
		{"source_fort_id", "Source Fort ID", r.SourceFortID},
		{"source_repo_id", "Source repo ID", r.SourceRepoID},
		{"target_fort_id", "Target Fort ID", r.TargetFortID},
		{"target_repo_id", "Target repo ID", r.TargetRepoID},
		{"peer_principal", "Peer principal", r.PeerPrincipal},
		{"base_sha", "Base SHA", r.BaseSHA},
		{"head_sha", "Head SHA", r.HeadSHA},
		{"head_tree_sha", "Head tree SHA", r.HeadTreeSHA},
		{"bundle_sha256", "Bundle SHA-256", r.BundleSHA256},
		{"quarantine_ref", "Quarantine ref", r.QuarantineRef},
	} {
		g.Details = append(g.Details, d)
		g.Action[d.Key] = d.Value
	}
	g.Digest = g.ComputeDigest()
	return g
}

// PeerRevisionBinding is the revision that a fix offer was accepted for. It never
// changes.
type PeerRevisionBinding struct {
	PeerRevision
	BoundAt time.Time `json:"bound_at"`
}

// RevisionImportStatus says where the objects of an import are. The values are
// those of the enum in Proto.
type RevisionImportStatus int32

const (
	RevisionImportQuarantined RevisionImportStatus = 1
	RevisionImportPromoted    RevisionImportStatus = 2
)

// RevisionImport is a receipt of the local Combine.
type RevisionImport struct {
	PeerRevision
	Status RevisionImportStatus
	// PromotedBranch is only set once it was promoted.
	PromotedBranch string
}

// PeerRevisions reads imported revisions from the Combine of this fort, always as
// they are now. A repository is given by name. Every failure to read, other than
// those named, is an ErrCombineUnavailable.
type PeerRevisions interface {
	// RevisionImport returns ErrRevisionImportNotFound if there is no such import.
	RevisionImport(ctx context.Context, repo, importID string) (*RevisionImport, error)
	// ReviewBranchTip returns the commit of a branch, or "" if there is no such
	// branch.
	ReviewBranchTip(ctx context.Context, repo, branch string) (string, error)
	// RepoID returns the immutable ID of the repository.
	RepoID(ctx context.Context, repo string) (string, error)
}

// PeerIntake is one stored intake.
type PeerIntake struct {
	// Seq orders intakes by when they were stored.
	Seq        int64
	ID         string
	InstanceID string
	State      PeerIntakeState
	// SenderPrincipal is the authenticated subject that submitted it.
	SenderPrincipal string
	// SourceFortID and TargetFortID come from this fort's configuration at the
	// time, never from the sender.
	SourceFortID  string
	TargetFortID  string
	Submission    PeerSubmission
	PayloadSHA256 string
	// PublicNote is only ever what an operator wrote for the peer.
	PublicNote string
	// WorkItemID is empty until accepted, and stays when the item is deleted.
	WorkItemID string
	Binding    *PeerRevisionBinding
	// DecidedBy and DecidedByKind name who accepted or declined it.
	DecidedBy     string
	DecidedByKind string
	DecidedAt     time.Time
	ReceivedAt    time.Time
	UpdatedAt     time.Time
}

// PeerIntakeDecision accepts or declines an intake.
type PeerIntakeDecision struct {
	IntakeID   string
	By, ByKind string
	At         time.Time
	// PublicNote is for a decline.
	PublicNote string
	// Item is the local item that an accept creates, and Binding its revision, for
	// a fix offer.
	Item    *WorkItem
	Binding *PeerRevisionBinding
}

// PeerIntakeFilter selects intakes of one instance, the newest first.
type PeerIntakeFilter struct {
	InstanceID string
	// State is 0 for all.
	State PeerIntakeState
	// BeforeSeq, unless 0, leaves out this one and all newer.
	BeforeSeq int64
	Limit     int
}

// PeerIntakeStore keeps peer intakes apart from work items.
type PeerIntakeStore interface {
	// CreatePeerIntake stores in unless there is one with its sender, instance and
	// handoff_id. It returns the stored one, and whether that is new.
	CreatePeerIntake(ctx context.Context, in *PeerIntake) (stored *PeerIntake, created bool, err error)
	// GetPeerIntake and the next two return ErrNotFound if there is none.
	GetPeerIntake(ctx context.Context, instanceID, intakeID string) (*PeerIntake, error)
	GetPeerIntakeByHandoff(ctx context.Context, sender, instanceID, handoffID string) (*PeerIntake, error)
	GetPeerIntakeByWorkItem(ctx context.Context, workItemID string) (*PeerIntake, error)
	ListPeerIntakes(ctx context.Context, f PeerIntakeFilter) ([]*PeerIntake, error)
	// AcceptPeerIntake stores the decision, the binding and the item together, and
	// DeclinePeerIntake the decision. Both return ErrPeerIntakeDecided and change
	// nothing if the intake isn't pending any more.
	AcceptPeerIntake(ctx context.Context, d *PeerIntakeDecision) error
	DeclinePeerIntake(ctx context.Context, d *PeerIntakeDecision) error
	// SetPeerIntakeProgress moves an accepted intake from one state to another. It
	// does nothing if the intake is in another state than from.
	SetPeerIntakeProgress(ctx context.Context, intakeID string, from, to PeerIntakeState, at time.Time) error
	// ListIntegrationConfigs returns the configs of all instances for an adapter.
	ListIntegrationConfigs(ctx context.Context, adapterType string) ([]IntegrationConfig, error)
}
