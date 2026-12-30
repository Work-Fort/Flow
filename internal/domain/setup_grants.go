// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"math"
	"time"
)

// Setup grants for newly created teams: see workfort/common/v1/delegation_opt_in.proto.
// An administrator opts in once per calling service and operation, and Flow then
// issues the permission by itself for each team that Hive created afterwards.
// Permissions that the policy gives by hand are separate and never stored here.

// SetupGrantRuleState says whether a rule issues grants. The values are those of
// commonv1.SetupGrantRuleState.
type SetupGrantRuleState int32

const (
	SetupGrantRuleEnabled   SetupGrantRuleState = 1
	SetupGrantRuleDisabled  SetupGrantRuleState = 2
	SetupGrantRuleSuspended SetupGrantRuleState = 3
)

// SetupGrantSuspension says why a rule was suspended. The values are those of
// commonv1.SetupGrantSuspensionReason.
type SetupGrantSuspension int32

const (
	SetupGrantEpochChanged     SetupGrantSuspension = 1
	SetupGrantHistoryRegressed SetupGrantSuspension = 2
	SetupGrantHistoryMismatch  SetupGrantSuspension = 3
)

// SetupGrantState is the state of an issued grant. The values are those of
// commonv1.SetupGrantState; 0 means that there is none.
type SetupGrantState int32

const (
	SetupGrantNone    SetupGrantState = 0
	SetupGrantActive  SetupGrantState = 1
	SetupGrantRevoked SetupGrantState = 2
)

// SetupGrantCutoff is the point in Hive's team history after which teams count as
// new.
type SetupGrantCutoff struct {
	Epoch  string
	Seq    uint64
	Digest string
}

// SetupGrantActor is the administrator who made a change; empty for Flow itself.
type SetupGrantActor struct {
	ID       string
	Username string
	Kind     string
	Issuer   string
}

// SetupGrantRule is the opt-in for one operation of one calling service.
type SetupGrantRule struct {
	Service   string
	Operation string
	State     SetupGrantRuleState
	Cutoff    SetupGrantCutoff
	// Suspension is only set when the rule is suspended.
	Suspension SetupGrantSuspension
	// Revision last changed this rule.
	Revision  int64
	UpdatedBy SetupGrantActor
	UpdatedAt time.Time
	// ActiveGrants counts the grants that work now, whatever the state of the rule.
	ActiveGrants uint32
}

// SetupGrantKey identifies a grant. It has no sequence number: another team can
// have the same one after Hive's database was restored.
type SetupGrantKey struct {
	Service   string
	Operation string
	TeamID    string
}

// SetupGrant is a permission that a rule issued.
type SetupGrant struct {
	SetupGrantKey
	State SetupGrantState
	// RuleRevision is the revision of the rule that issued it.
	RuleRevision int64
	IssuedAt     time.Time
	RevokedAt    time.Time // zero unless revoked
	RevokedBy    SetupGrantActor
}

// SetupGrantReplayKey is the idempotency key of one administrator.
type SetupGrantReplayKey struct {
	Issuer  string
	Subject string
	Key     string
}

// SetupGrantRuleChange turns operations of one service on or off.
type SetupGrantRuleChange struct {
	Replay      SetupGrantReplayKey
	RequestHash string
	Service     string
	Operations  []string
	// BaseRevision is the revision the administrator saw; nil: no check.
	BaseRevision *int64
	// Enable turns the operations on, with Cutoff for those that are not on yet.
	// Otherwise they are turned off.
	Enable bool
	// Cutoff may be nil if every operation is on already.
	Cutoff *SetupGrantCutoff
	By     SetupGrantActor
	At     time.Time
	// Respond makes the answer that is stored for a repeated request.
	Respond func(rules []SetupGrantRule, revision int64) (string, error)
	// Audit makes the event of a change that took effect.
	Audit func(revision int64) *AuditEvent
}

// SetupGrantSuspend suspends a rule that is still on with Cutoff.
type SetupGrantSuspend struct {
	Service   string
	Operation string
	Cutoff    SetupGrantCutoff
	Reason    SetupGrantSuspension
	At        time.Time
	Audit     *AuditEvent
}

// SetupGrantIssue issues a grant under a rule that is still on with Cutoff.
type SetupGrantIssue struct {
	SetupGrantKey
	Cutoff SetupGrantCutoff
	At     time.Time
	Audit  *AuditEvent
}

// SetupGrantRevocation revokes issued grants of one service.
type SetupGrantRevocation struct {
	Service    string
	Operations []string
	// TeamIDs are the teams, unless AllTeams is set.
	TeamIDs  []string
	AllTeams bool
	By       SetupGrantActor
	At       time.Time
	// Audit makes the event for the teams whose grants were revoked.
	Audit func(revoked []SetupGrantKey) *AuditEvent
}

// SetupGrantFilter selects grants; an empty field matches everything.
type SetupGrantFilter struct {
	SetupGrantKey
	IncludeRevoked bool
	// After is the last grant of the previous page, or nil.
	After *SetupGrantKey
	Limit int
}

// SetupGrantStore keeps the opt-in rules and the grants issued under them. Every
// change runs alone: of a revocation and an issue, whoever commits first wins.
type SetupGrantStore interface {
	// ListSetupGrantRules returns every rule that was ever enabled, by service and
	// operation, and the current revision, which is 0 at first.
	ListSetupGrantRules(ctx context.Context) ([]SetupGrantRule, int64, error)
	// GetSetupGrantRule returns ErrNotFound if the operation was never enabled.
	GetSetupGrantRule(ctx context.Context, service, operation string) (*SetupGrantRule, error)
	// GetSetupGrantReplay returns the hash and the answer of a request that was
	// saved, or ErrNotFound.
	GetSetupGrantReplay(ctx context.Context, key SetupGrantReplayKey) (hash, response string, err error)
	// ChangeSetupGrantRules saves a change and its answer together. A repeated
	// request returns the first answer and changes nothing. It returns the event it
	// stored, if any. ErrProvisioningKeyUsed: the key belongs to another request;
	// ErrStaleRevision: the rules changed since BaseRevision.
	ChangeSetupGrantRules(ctx context.Context, in SetupGrantRuleChange) (response string, event *AuditEvent, err error)
	// SuspendSetupGrantRule reports whether it suspended the rule. One that is off or
	// has another cutoff stays as it is.
	SuspendSetupGrantRule(ctx context.Context, in SetupGrantSuspend) (bool, error)

	// HasSetupGrantPath reports whether service has an enabled rule or an active
	// grant for operation, whatever the team.
	HasSetupGrantPath(ctx context.Context, service, operation string) (bool, error)
	// GetSetupGrantState returns SetupGrantNone if none was ever issued.
	GetSetupGrantState(ctx context.Context, key SetupGrantKey) (SetupGrantState, error)
	// IssueSetupGrant returns the state of the grant afterwards and whether this call
	// issued it. SetupGrantNone: the rule is off or has another cutoff. A revoked
	// grant is never issued again.
	IssueSetupGrant(ctx context.Context, in SetupGrantIssue) (SetupGrantState, bool, error)
	ListSetupGrants(ctx context.Context, f SetupGrantFilter) ([]SetupGrant, error)
	// RevokeSetupGrants revokes the active grants that match, for good, and returns
	// them and the event it stored, if any.
	RevokeSetupGrants(ctx context.Context, in SetupGrantRevocation) ([]SetupGrantKey, *AuditEvent, error)
}

// DirectorySnapshot is one answer of Hive's team directory with the proof of the
// order in which teams were created.
type DirectorySnapshot struct {
	Teams []DirectoryTeam
	// The tip of the history. An older Hive sends none of it.
	Epoch     string
	Watermark *uint64
	Digest    string
}

// HasHistory reports whether all three history fields are there.
func (d *DirectorySnapshot) HasHistory() bool {
	return d.Epoch != "" && d.Watermark != nil && *d.Watermark <= math.MaxInt64 && d.Digest != ""
}

// Contradictory reports whether the numbers and digests can't all be true.
func (d *DirectorySnapshot) Contradictory() bool {
	if d.Watermark == nil {
		return false
	}
	seen := map[uint64]bool{}
	for _, t := range d.Teams {
		n := t.CreatedSeq
		if n == 0 {
			continue
		}
		if seen[n] || n > *d.Watermark || n == *d.Watermark && t.HistoryDigest != "" && t.HistoryDigest != d.Digest {
			return true
		}
		seen[n] = true
	}
	return false
}

// TeamCheckpoint is Hive's history digest at one sequence number, with the tip at
// the time of the read.
type TeamCheckpoint struct {
	Epoch         string
	Watermark     uint64
	Seq           uint64
	HistoryDigest string
	TipDigest     string
}

// TeamHistory is a TeamDirectory that proves the order in which teams were
// created. Every call asks Hive.
type TeamHistory interface {
	TeamDirectory
	// ReadDirectory returns the whole directory. fresh asks for a full answer, not
	// for a confirmation that an earlier one still holds.
	ReadDirectory(ctx context.Context, fresh bool) (*DirectorySnapshot, error)
	ReadTeamCheckpoint(ctx context.Context, seq uint64) (*TeamCheckpoint, error)
}
