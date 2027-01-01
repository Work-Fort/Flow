// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	// ErrGateSubjectRefused means an item cannot enter a gate, or be approved
	// there, because what the approval is for cannot be established.
	ErrGateSubjectRefused = errors.New("approval subject refused")
	// ErrGateSubjectMismatch means an approval names another subject than the
	// one saved at the gate, or none.
	ErrGateSubjectMismatch = errors.New("approval is not for the saved subject")
)

// GateKindWorkItemContent is the subject kind of a gate that approves the work
// item's own description and attachments as they are.
const GateKindWorkItemContent = "work_item_content"

const (
	// AuditEventGateApprovalInvalidated: what was approved at a gate changed
	// afterwards, so the approval ended and the item went back.
	AuditEventGateApprovalInvalidated AuditEventType = "gate_approval_invalidated"
	// AuditEventRequiredApprovalRemoved: someone who may decide at the blocking
	// gate removed the link to an item whose approval was still required. It is
	// not an approval.
	AuditEventRequiredApprovalRemoved AuditEventType = "required_approval_removed"
)

// AuditEventGateSubjectFrozen: an item entered a gate and Flow saved what an
// approval there is for.
const AuditEventGateSubjectFrozen AuditEventType = "gate_subject_frozen"

// GateSubjectConfig makes the approvals of a gate step be for one exact
// action, saved when an item enters the gate. String values may hold
// {{item.id}}, {{item.instance_id}} and {{field.NAME}}. A config has either
// Params, which a resolver of Kind turns into the action (and checks), or Ref
// and Details, which are the action as they are. For GateKindPeerRevision and
// GateKindWorkItemContent it has none of them.
type GateSubjectConfig struct {
	// Kind is an open lowercase name of the action.
	Kind    string              `json:"kind"`
	Params  map[string]string   `json:"params,omitempty"`
	Ref     string              `json:"ref,omitempty"`
	Details []GateSubjectDetail `json:"details,omitempty"`
}

// GateSubjectDetail is one line an approver sees before approving.
type GateSubjectDetail struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
}

var (
	gateSubjectKind = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	gateSubjectKey  = regexp.MustCompile(`^[a-z0-9][a-z0-9_]{0,62}$`)
	immutableRef    = regexp.MustCompile(`^(?:[0-9a-f]{40}|(?:sha256:)?[0-9a-f]{64})$`)
)

// Validate reports a config that can never give a subject.
func (c *GateSubjectConfig) Validate() error {
	if c == nil {
		return nil
	}
	if !gateSubjectKind.MatchString(c.Kind) {
		return fmt.Errorf("%w: approval subject: kind %q must be lowercase letters, digits, '.', '_' or '-'", ErrValidation, c.Kind)
	}
	if c.Kind == GateKindPeerRevision || c.Kind == GateKindWorkItemContent {
		if len(c.Params) > 0 || c.Ref != "" || len(c.Details) > 0 {
			return fmt.Errorf("%w: approval subject: %s takes only the kind; Flow works out the rest", ErrValidation, c.Kind)
		}
		return nil
	}
	if (len(c.Params) > 0) == (c.Ref != "") {
		return fmt.Errorf("%w: approval subject: give either params or ref", ErrValidation)
	}
	if len(c.Params) > 0 && len(c.Details) > 0 {
		return fmt.Errorf("%w: approval subject: details go with ref, not with params", ErrValidation)
	}
	seen := map[string]bool{}
	for _, d := range c.Details {
		if !gateSubjectKey.MatchString(d.Key) || seen[d.Key] {
			return fmt.Errorf("%w: approval subject: detail key %q is not a lowercase name or is used twice", ErrValidation, d.Key)
		}
		seen[d.Key] = true
		if strings.TrimSpace(d.Label) == "" || strings.TrimSpace(d.Value) == "" {
			return fmt.Errorf("%w: approval subject: detail %q needs a label and a value", ErrValidation, d.Key)
		}
	}
	return nil
}

// ValidateGateSubjects checks the approval subjects of a template's steps, and
// that only gates have the settings of a gate.
func ValidateGateSubjects(steps []Step) error {
	for _, st := range steps {
		if a := st.Approval; a != nil && st.Type != StepTypeGate && (a.RequireSignature || a.AllowNonApproverClose) {
			return fmt.Errorf("%w: step %q: only a gate step can have require_signature or allow_non_approver_close", ErrValidation, st.Key)
		}
		if err := validatePinnedApproval(st); err != nil {
			return err
		}
		if st.Approval == nil || st.Approval.Subject == nil {
			continue
		}
		if st.Type != StepTypeGate {
			return fmt.Errorf("%w: step %q: only a gate step can have an approval subject", ErrValidation, st.Key)
		}
		if err := st.Approval.Subject.Validate(); err != nil {
			return fmt.Errorf("step %q: %w", st.Key, err)
		}
	}
	return nil
}

// validatePinnedApproval checks who a step lets approve. A gate that nobody, or
// not enough people, could ever approve is refused, and so is one that opens
// without any approval.
func validatePinnedApproval(st Step) error {
	a := st.Approval
	if a == nil || !a.HumanOnly && len(a.AllowedApprovers) == 0 {
		return nil
	}
	if st.Type != StepTypeGate {
		return fmt.Errorf("%w: step %q: only a gate step can have human_only or allowed_approvers", ErrValidation, st.Key)
	}
	if a.RequiredApprovers < 1 {
		return fmt.Errorf("%w: step %q: human_only and allowed_approvers need required_approvers of at least 1", ErrValidation, st.Key)
	}
	seen := map[string]bool{}
	for _, name := range a.AllowedApprovers {
		key := strings.ToLower(strings.TrimSpace(name))
		if key == "" || seen[key] {
			return fmt.Errorf("%w: step %q: allowed_approvers has an empty or repeated name %q", ErrValidation, st.Key, name)
		}
		seen[key] = true
	}
	if len(seen) > 0 && a.RequiredApprovers > len(seen) {
		return fmt.Errorf("%w: step %q: required_approvers is %d, but allowed_approvers has only %d", ErrValidation, st.Key, a.RequiredApprovers, len(seen))
	}
	return nil
}

// HookActionPromoteRelease is the hook action that makes what a gate approved
// live, before the item leaves the gate (see ReleasePromoter).
const HookActionPromoteRelease = "promote_release"

// ValidateReleaseHooks checks that every promote_release hook is on an approval
// transition of a gate with an approval subject: only there is it known what
// was approved. Elsewhere the hook could never run.
func ValidateReleaseHooks(t *WorkflowTemplate) error {
	for _, h := range t.IntegrationHooks {
		if h.Action != HookActionPromoteRelease {
			continue
		}
		if h.AdapterType != "combine" {
			return fmt.Errorf("%w: a %s hook needs the adapter combine, not %q", ErrValidation, h.Action, h.AdapterType)
		}
		if !approvesSubject(t, h.TransitionID) {
			return fmt.Errorf("%w: a %s hook goes on a transition that an approval takes out of a gate with an approval subject; %q is not one", ErrValidation, h.Action, h.TransitionID)
		}
	}
	return nil
}

// approvesSubject reports whether an approval for a saved subject can take the
// transition.
func approvesSubject(t *WorkflowTemplate, transitionID string) bool {
	for _, tr := range t.Transitions {
		if tr.ID != transitionID {
			continue
		}
		for _, st := range t.Steps {
			if st.ID == tr.FromStepID {
				return st.Type == StepTypeGate && st.Approval != nil && st.Approval.Subject != nil && st.Approval.RejectionStepID != tr.ToStepID
			}
		}
	}
	return false
}

// ImmutableRef reports whether ref is a full lowercase commit SHA or a SHA-256
// digest: never a branch, a tag or another name that can move.
func ImmutableRef(ref string) bool { return immutableRef.MatchString(ref) }

// GateSubject is the exact action the approvals of one visit to a gate are
// for. It is saved when the item enters the gate and never changes: entering
// again saves another one, which needs its own approvals.
type GateSubject struct {
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	StepID     string `json:"step_id"`
	Kind       string `json:"kind"`
	// Ref is the immutable reference to what is acted on.
	Ref     string              `json:"ref"`
	Details []GateSubjectDetail `json:"details,omitempty"`
	// Action holds the resolved inputs of the action by name, for the step
	// that carries it out.
	Action map[string]string `json:"action,omitempty"`
	// Digest covers all of the above but the IDs (see ComputeDigest).
	Digest    string    `json:"digest"`
	CreatedAt time.Time `json:"created_at"`
}

// ComputeDigest returns the lowercase hex SHA-256 of the whole action: kind,
// ref, details in order and action inputs sorted by name. Each value is
// written as "<length in bytes>:<value>\n" and each list after its length, so
// no two actions have the same form.
func (g *GateSubject) ComputeDigest() string {
	h := sha256.New()
	put := func(vals ...string) {
		for _, v := range vals {
			fmt.Fprintf(h, "%d:%s\n", len(v), v)
		}
	}
	put("workfort.flow.gate-subject.1", g.Kind, g.Ref, strconv.Itoa(len(g.Details)))
	for _, d := range g.Details {
		put(d.Key, d.Label, d.Value)
	}
	put(strconv.Itoa(len(g.Action)))
	for _, k := range slices.Sorted(maps.Keys(g.Action)) {
		put(k, g.Action[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Limits of an action input that a search can name.
const (
	MaxSubjectActionKey   = 63
	MaxSubjectActionValue = 256
)

// SearchableAction reports whether a work item search can name the action
// input key:value (WorkItemSearchFilter.SubjectAction). Stores index only such
// inputs.
func SearchableAction(key, value string) bool {
	return key != "" && len(key) <= MaxSubjectActionKey && len(value) <= MaxSubjectActionValue &&
		utf8.ValidString(key) && utf8.ValidString(value) && !strings.Contains(key+value, "\x00")
}

// SinkBuild is a finished Nexus job of an item whose outputs went to an
// output sink: what Flow submitted and what the job returned.
type SinkBuild struct {
	// JobID, SinkType, Target and Commit (build.ref, a full commit SHA) are
	// what Flow submitted, never what the job or its receipt says.
	JobID    string
	SinkType string
	Target   string
	Commit   string
	Receipt  NexusSinkReceipt
}

// GateSubjectRequest is what a resolver turns into a subject.
type GateSubjectRequest struct {
	// Params are the config's params with their placeholders filled in; one
	// that names a field the item lacks is empty.
	Params map[string]string
	// Build returns the item's latest build with an output sink, or an
	// ErrGateSubjectRefused that says why there is none to approve.
	Build func(ctx context.Context) (*SinkBuild, error)
}

// GateSubjectResolver works out the subject of one kind: Ref, Details and
// Action. It refuses with ErrGateSubjectRefused; other errors mean that the
// answer is not known now.
type GateSubjectResolver interface {
	ResolveGateSubject(ctx context.Context, req GateSubjectRequest) (*GateSubject, error)
}

// GateSubjectStore reads saved approval subjects. PatchWorkItem saves them.
type GateSubjectStore interface {
	// LatestGateSubject returns the subject saved when the item last entered
	// the step, or ErrNotFound.
	LatestGateSubject(ctx context.Context, workItemID, stepID string) (*GateSubject, error)
}
