// SPDX-License-Identifier: Apache-2.0

// Package workflow contains the core workflow engine business logic.
// The Service type owns the transition and approval logic that was
// previously inlined in the Huma handler closures.
package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/liveness"
)

// Service executes workflow operations against a domain.Store.
type Service struct {
	// subjectResolvers resolve approval subjects by kind.
	subjectResolvers map[string]domain.GateSubjectResolver
	store            domain.Store
	identity         domain.IdentityProvider
	evaluators       domain.Evaluators
	chat             domain.ChatProvider
	forges           *domain.ForgeRegistry
	workers          *workerState
	handIns          handInNotices
	// gateCardAnswers lets one answer to a gate card be applied at a time.
	gateCardAnswers sync.Mutex
	// rules runs instance rules (see rules.go).
	rules ruleEngine
	nexus *nexusState
	live  *NexusLive
	// hiveProjects are the operator's Hive projects of Flow projects (see
	// WithHiveProjects).
	hiveProjects map[string]string
	// defaultNotifyChannel: see WithDefaultNotifyChannel.
	defaultNotifyChannel string
	// principals: see WithPrincipals.
	principals domain.PrincipalDirectory
	// gateCardAuthz: see WithGateCardAuthorizer.
	gateCardAuthz GateCardAuthorizer
	// external: see WithExternalCallers.
	external ExternalCallers
	// media: see WithMedia.
	media *MediaConfig
	// metrics: see WithMetrics.
	metrics domain.MetricsRecorder
	// loops: see WithLoops.
	loops *liveness.Loops
	// modelIssues: see WithModelIssues.
	modelIssues modelIssueState
	// teamDirectory: see WithTeamDirectory.
	teamDirectory domain.TeamDirectory
	// fortID and peerRevisions: see WithPeerIntake.
	fortID        string
	peerRevisions domain.PeerRevisions
	// agentMemory: see WithAgentMemory.
	agentMemory domain.AgentMemorySource
	// autoStart: see auto_start.go.
	autoStart autoStartState
	// advanceLocks: see lockItemAdvance.
	advanceLocks [64]sync.Mutex
	// workWakes: see work_wakes.go.
	workWakes workWakeState
	// agentWakes: see WithAgentWakes.
	agentWakes AgentWakes
	// holds: see hold_delivery.go.
	holds holdState
	// pause: see fleet_pause.go.
	pause fleetPauseState
	// hints: see item_hints.go.
	hints ItemHints
	// ruleWakes: see WithRuleWakes.
	ruleWakes func(context.Context, RuleWake) error
	// actions: see WithWorkflowActions.
	actions domain.WorkflowActions
	// changes: see WithChangePublisher.
	changes ChangePublisher
}

// lockItemAdvance serializes, within this daemon, the auto-advance decisions
// of one work item (striped by its ID) and returns the unlock function.
func (s *Service) lockItemAdvance(itemID string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(itemID))
	mu := &s.advanceLocks[h.Sum32()%uint32(len(s.advanceLocks))]
	mu.Lock()
	return mu.Unlock
}

// CurrentStepID returns the step work item id is at.
func (s *Service) CurrentStepID(ctx context.Context, id string) (string, error) {
	w, err := s.store.GetWorkItem(ctx, id)
	if err != nil {
		return "", err
	}
	return w.CurrentStepID, nil
}

// New creates a new Service. identity and chat may each be nil — if so,
// role checks and chat notifications are skipped respectively.
func New(store domain.Store, identity domain.IdentityProvider, evaluators domain.Evaluators) *Service {
	return &Service{store: store, identity: identity, evaluators: evaluators, metrics: domain.NopMetrics{}, handIns: handInNotices{retryDelays: handInRetryDelays}, live: &NexusLive{}}
}

// WithChat sets the optional ChatProvider. Returns s for chaining.
func (s *Service) WithChat(chat domain.ChatProvider) *Service {
	s.chat = chat
	return s
}

// WithMetrics counts rule runs and worker exits on m; nil keeps them
// uncounted. Returns s for chaining.
func (s *Service) WithMetrics(m domain.MetricsRecorder) *Service {
	if m != nil {
		s.metrics = m
	}
	return s
}

// WithLoops registers the service's background loops in l when they start.
// Returns s for chaining.
func (s *Service) WithLoops(l *liveness.Loops) *Service {
	s.loops = l
	return s
}

// WithModelIssues reads Hive's model issues from src for the rules that fire
// on hive.model_issue. Returns s for chaining.
func (s *Service) WithModelIssues(src domain.ModelIssueSource) *Service {
	s.modelIssues.src = src
	return s
}

// WithDefaultNotifyChannel sends notices for which no channel is configured to
// channel, instead of to one named after the repository or project. Empty keeps
// that guess. Returns s for chaining.
func (s *Service) WithDefaultNotifyChannel(channel string) *Service {
	s.defaultNotifyChannel = channel
	return s
}

// WithForges sets the optional ForgeRegistry for outbound Combine/GitHub hooks
// and PR state synchronization. Returns s for chaining.
func (s *Service) WithForges(r *domain.ForgeRegistry) *Service {
	s.forges = r
	return s
}

// TransitionRequest holds all parameters for a work item transition.
type TransitionRequest struct {
	WorkItemID   string
	TransitionID string
	// ActorAgentID is the actor the client names. It is who moves the item
	// only without an authenticated caller; otherwise a name other than the
	// caller's is recorded as "on behalf of" and decides nothing.
	ActorAgentID string
	// ActorRoleID is the role the client names. Guards see it only when the
	// authenticated caller holds it (see guardRole).
	ActorRoleID string
	Reason      string
	// Report is an optional Markdown report sent with the transition, at most
	// MaxReportBytes. It is stored redacted with the history entry, and a
	// hand-in's ready-for-review notice shows it.
	Report string
	// Authorize, when set, is called with any extra capability the chosen
	// transition requires beyond work_item:write (currently MergeCapability
	// for transitions carrying a merge_pr hook). A non-nil error aborts the
	// transition. Nil skips the check (trusted internal callers).
	Authorize func(ctx context.Context, capability string) error
	// OverrideWorkCheck skips the transition's require_commits check. It needs
	// a Reason and a caller who is not the item's own worker.
	OverrideWorkCheck bool
	// OverrideChecks, when set, lets a merge_pr transition merge although
	// checks have not passed or cannot be read. The value is the reason and
	// must not be blank; Reason does not count.
	OverrideChecks *string
	// CallerIDs are the names of the authenticated caller, canonical name
	// first. Unlike ActorAgentID the client cannot choose them.
	CallerIDs []string
	// CallerGroups are the authenticated caller's identity groups; guards
	// see them as actor.groups.
	CallerGroups []string
	// Caller is the authenticated caller as a principal, recorded with the
	// transition. Internal callers leave it empty.
	Caller Approver
	// AuthMethod is as in ApproveRequest.
	AuthMethod string
	// Actor is the authenticated caller for the merge policy and for other
	// services. Without it nothing that needs a person is done.
	Actor *ActionActor
}

// ApproveRequest holds all parameters for an approval decision.
type ApproveRequest struct {
	WorkItemID string
	// AgentID is the approver the client names. It is the approver only
	// without CallerID; otherwise another name is recorded as "on behalf of".
	AgentID string
	// CallerID is the authenticated caller's name: who approves.
	CallerID string
	Comment  string
	// FieldsPatch, when set, is merged onto the item's fields (a null value
	// deletes a key) as part of the approval, before the item advances, so
	// that the step it advances to sees them (say, its timed_wake).
	FieldsPatch map[string]json.RawMessage
	// TransitionID, when set, is the gate's outgoing transition the
	// approval takes once the threshold is met. It must not lead to the
	// rejection step, and its guard must pass for the approver.
	TransitionID string
	// AuthMethod is how the caller authenticated ("oidc", "mtls", "key" or
	// empty when unknown); see checkApproverRole.
	AuthMethod string
	// Groups are the caller's identity groups.
	Groups []string
	// SubjectDigest is the digest of the subject the approver saw. A gate
	// with an approval subject needs it to match the saved one.
	SubjectDigest string
	// Signature is what the approver's device signed. It is stored as it is
	// and never verified; a gate may refuse decisions without one.
	Signature *domain.ApprovalSignature
	// Approver is the caller as a principal, recorded with the approval.
	Approver Approver
	// Actor is as in TransitionRequest.
	Actor *ActionActor
	// FirstCommit, when set, is the full SHA that the approver allows to become
	// the first commit of the default branch of a new, empty upstream repository.
	FirstCommit string
}

// RejectRequest holds all parameters for a rejection decision.
type RejectRequest struct {
	WorkItemID string
	// AgentID and CallerID are as in ApproveRequest.
	AgentID  string
	CallerID string
	Comment  string
	// AuthMethod and Groups are as in ApproveRequest.
	AuthMethod string
	Groups     []string
	Approver   Approver
	// Signature is as in ApproveRequest.
	Signature *domain.ApprovalSignature
}

// transitionActor is who req is made by: the authenticated caller, or else the
// actor the client names.
func transitionActor(req TransitionRequest) string {
	if len(req.CallerIDs) > 0 {
		return firstNonEmpty(req.CallerIDs[0], req.ActorAgentID)
	}
	return firstNonEmpty(req.ActorAgentID)
}

// onBehalfOf is the name a client gave for the actor when it is not actor, who
// really acted; otherwise "". It is recorded next to the actor and decides
// nothing.
func onBehalfOf(actor, named string) string {
	if named = strings.TrimSpace(named); !strings.EqualFold(named, actor) {
		return named
	}
	return ""
}

// auditActor adds to an audit payload who acted and, when the client named
// someone else, for whom.
func auditActor(payload map[string]any, actor, named string) map[string]any {
	payload["actor_agent_id"] = actor
	if other := onBehalfOf(actor, named); other != "" {
		payload["on_behalf_of"] = other
	}
	return payload
}

// guardRole is the role transition guards see as actor.role_id. A client may
// name any role, so with an authenticated caller it counts only if the caller
// holds it: as one of their groups, or else as one of their Hive roles.
// Otherwise guards see no role. Without an authenticated caller (internal
// actors, or a daemon without authentication) the named role is used.
func (s *Service) guardRole(ctx context.Context, req TransitionRequest, guard string) (string, error) {
	role := strings.TrimSpace(req.ActorRoleID)
	if role == "" || len(req.CallerIDs) == 0 || slices.Contains(req.CallerGroups, role) {
		return role, nil
	}
	// Other guards must not depend on Hive being reachable.
	if s.identity == nil || !strings.Contains(guard, "role_id") {
		return "", nil
	}
	err := s.checkActorHasRole(ctx, transitionActor(req), role)
	if errors.Is(err, domain.ErrPermissionDenied) || errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return role, nil
}

// newID generates a prefixed short ID.
func newID(prefix string) string {
	id := strings.ReplaceAll(uuid.New().String(), "-", "")
	return fmt.Sprintf("%s_%s", prefix, id[:8])
}

// TransitionItem moves a work item to a new step via the named transition.
// Returns the updated work item on success. Errors:
//   - domain.ErrNotFound if the work item does not exist
//   - domain.ErrInvalidTransition if the transition ID is unknown or the item
//     is not currently at the transition's from-step
//   - domain.ErrGuardDenied if the transition guard expression evaluates false
//   - ErrReportTooLarge if the report is over MaxReportBytes
//   - domain.ErrInvalidGuard if the guard expression is malformed
//   - domain.ErrHandInRefused if the transition requires commits and the item's
//     branch has none, or none since it was sent back
//   - domain.ErrChecksNotPassed if the transition merges a pull request whose
//     checks have not passed (see TransitionRequest.OverrideChecks)
//   - domain.ErrGateRequiresApproval if the item is at a gate and the transition
//     is not marked close_without_publishing (see authorizeClose for those)
//   - ErrApprovalRequired if the transition takes the item on although an item it
//     depends on is not approved
func (s *Service) TransitionItem(ctx context.Context, req TransitionRequest) (*domain.WorkItem, error) {
	report, err := CleanReport(req.Report)
	if err != nil {
		return nil, err
	}
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}

	inst, err := s.store.GetInstance(ctx, w.InstanceID)
	if err != nil {
		return nil, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, err
	}

	tr := findTransition(tmpl, req.TransitionID)
	if tr == nil {
		return nil, domain.ErrInvalidTransition
	}

	if w.CurrentStepID != tr.FromStepID {
		return nil, domain.ErrInvalidTransition
	}
	if err := domain.RequireFilled(tr.RequiredRoleID); err != nil {
		return nil, err
	}

	if req.Authorize != nil && transitionHasAction(tmpl, tr.ID, "merge_pr") {
		if err := req.Authorize(ctx, MergeCapability); err != nil {
			if errors.Is(err, domain.ErrPermissionDenied) {
				err = fmt.Errorf("%w: %w", domain.ErrMissingRight, err)
			}
			return nil, err
		}
	}

	if transitionHasAction(tmpl, tr.ID, "merge_pr") {
		if _, err := s.checkMergePolicy(ctx, inst, req.Actor); err != nil {
			return nil, err
		}
	}

	if transitionHasAction(tmpl, tr.ID, actionRequireReason) && strings.TrimSpace(req.Reason) == "" {
		return nil, fmt.Errorf("%w: the transition %s requires a reason", domain.ErrValidation, cmp.Or(tr.Key, tr.ID))
	}

	// Refuse to directly transition out of a gate step. Callers must use
	// ApproveItem/RejectItem to satisfy the approval threshold first. Closing
	// without publishing is the exception, with its own checks.
	if closesWithoutPublishing(tmpl, tr.ID) {
		if waitsForCeremony(tmpl, w.CurrentStepID) && !isTerminalStep(tmpl, tr.ToStepID) {
			return nil, domain.ErrGateRequiresApproval
		}
		if err := s.authorizeClose(ctx, tmpl, inst, w, req); err != nil {
			return nil, err
		}
	} else {
		for i := range tmpl.Steps {
			if tmpl.Steps[i].ID == w.CurrentStepID && tmpl.Steps[i].Type == domain.StepTypeGate {
				return nil, domain.ErrGateRequiresApproval
			}
		}
	}

	if goesForward(tmpl, tr) {
		if err := s.requireApprovals(ctx, w.ID); err != nil {
			return nil, err
		}
	}

	reworkHead := ""
	switch {
	case reworksOpenPR(tmpl, tr.ID):
		if reworkHead, err = s.authorizeRework(ctx, tmpl, inst, w, req); err != nil {
			return nil, err
		}
	case reworksFromReview(tmpl, tr.ID):
		if err := s.authorizeReviewRework(inst, w, req); err != nil {
			return nil, err
		}
	}

	// Role check: if the transition requires a role and identity is configured,
	// verify the actor holds that role, as a group or in Hive.
	actor := transitionActor(req)
	if tr.RequiredRoleID != "" && s.identity != nil && !slices.Contains(req.CallerGroups, tr.RequiredRoleID) {
		if err := s.checkActorHasRole(ctx, actor, tr.RequiredRoleID); err != nil {
			return nil, err
		}
	}

	// Build guard context. Populate approval counts so that guards using
	// approval.count work correctly. The original handler left Approval
	// zero-valued, meaning guards on approval.count always saw 0.
	approvedCount, rejectionCount, err := s.approvalCounts(ctx, tmpl, w, nil)
	if err != nil {
		return nil, err
	}

	role, err := s.guardRole(ctx, req, tr.Guard)
	if err != nil {
		return nil, err
	}
	guardCtx := domain.GuardContext{
		Item: s.guardItem(ctx, w, itemFields(w)),
		Actor: domain.GuardActor{
			RoleID:  role,
			AgentID: actor,
			Groups:  req.CallerGroups,
		},
		Approval: domain.GuardApproval{
			Count:      approvedCount,
			Rejections: rejectionCount,
		},
	}

	if err := refuseIceboxStart(tmpl, w, tr.ToStepID); err != nil {
		return nil, err
	}
	if err := s.refuseOverMaxWIP(ctx, tmpl, inst, w, tr.ToStepID); err != nil {
		return nil, err
	}
	if err := s.evaluators.EvaluateGuard(tr.Guard, guardCtx); err != nil {
		return nil, err
	}
	if err := CheckTimedWake(tmpl, w, tr.ToStepID); err != nil {
		return nil, err
	}

	overridden := req.OverrideWorkCheck && transitionHasAction(tmpl, tr.ID, actionRequireCommits)
	if overridden {
		if err := s.authorizeWorkCheckOverride(inst, w, req); err != nil {
			return nil, err
		}
	}
	checks, err := newChecksOverride(tmpl, tr.ID, req)
	if err != nil {
		return nil, err
	}
	if transitionHasAction(tmpl, tr.ID, actionRequireCommits) {
		if err := checkSquashTitle(tmpl, inst, w); err != nil {
			return nil, err
		}
	}
	if err := s.runPreCommitHooks(ctx, tmpl, inst, w, tr.ID, hookOverrides{skipWorkCheck: overridden, checks: checks, actor: actor, principal: req.Caller, caller: req.Actor}); err != nil {
		return nil, err
	}

	// The old approval goes before the item moves: if the reset fails nothing
	// has moved, and if the move fails the approval is gone, never standing at
	// the step the item came back to.
	reworksPR := reworksOpenPR(tmpl, tr.ID)
	if reworksPR {
		if err := s.resetForRework(ctx, w, reworkHead, req.Reason); err != nil {
			return nil, err
		}
	}
	moveCtx := withGateDecision(ctx, gateDecision{actor: actor, transitionID: tr.ID})
	movedAt := domain.NormalizeTimestamp(time.Now()) // before anyone can decide at the new step
	if err := s.moveItem(moveCtx, tmpl, inst, w, tr.ToStepID); err != nil {
		if reworksPR {
			if derr := s.store.DeletePRRework(context.WithoutCancel(ctx), w.ID); derr != nil {
				log.Warn("could not remove the rework record of an item that did not move", "work_item", w.ID, "err", derr)
			}
		}
		return nil, err
	}
	if closesWithoutPublishing(tmpl, tr.ID) {
		// The item is closed and its pull request is not open: no rework is left.
		if derr := s.store.DeletePRRework(context.WithoutCancel(ctx), w.ID); derr != nil {
			log.Warn("could not remove the rework record of a closed item", "work_item", w.ID, "err", derr)
		}
	}

	h := &domain.TransitionHistory{
		ID:           newID("th"),
		WorkItemID:   w.ID,
		FromStepID:   tr.FromStepID,
		ToStepID:     tr.ToStepID,
		TransitionID: tr.ID,
		TriggeredBy:  actor,
		OnBehalfOf:   onBehalfOf(actor, req.ActorAgentID),
		Reason:       req.Reason,
		Report:       report,

		PrincipalKind: req.Caller.Kind,
		Principal:     req.Caller.Principal,
		Timestamp:     movedAt,
	}
	if err := s.store.RecordTransition(ctx, h); err != nil {
		return nil, err
	}

	if overridden {
		s.auditWorkCheckOverride(ctx, inst, w, tr.ID, req)
	}

	s.fireTransitionHooks(ctx, tmpl, inst, w, h)

	return s.store.GetWorkItem(ctx, w.ID)
}

// ApproveItem records an approval for a work item at a gate step and
// auto-advances the item when the approval threshold is met (mode=any).
// Returns the updated work item. Errors:
//   - domain.ErrNotFound if the work item does not exist
//   - domain.ErrNotAtGateStep if the item is not currently at a gate step
//   - domain.ErrSignatureRequired if the gate requires a signature and req has none
func (s *Service) ApproveItem(ctx context.Context, req ApproveRequest) (*domain.WorkItem, error) {
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}

	currentStep, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, err
	}
	if currentStep == nil || currentStep.Type != domain.StepTypeGate {
		return nil, domain.ErrNotAtGateStep
	}

	if err := checkSignature(currentStep, req.Signature); err != nil {
		return nil, err
	}

	approver := firstNonEmpty(req.CallerID, req.AgentID)
	subject, err := s.currentSubject(ctx, currentStep, w)
	if err != nil {
		return nil, err
	}
	// Also an edit that Flow has not seen yet ends what was shown.
	var edited bool
	if subject, edited, err = s.refreshContent(ctx, tmpl, inst, currentStep, w, subject, approver); err != nil {
		return nil, err
	}
	if edited {
		s.withdrawStaleGateCards(ctx, inst, currentStep, w, "")
	}
	if err := checkSubjectDigest(subject, req.SubjectDigest); err != nil {
		return nil, err
	}
	explicit, err := s.checkApproval(ctx, tmpl, currentStep, w, req)
	if err != nil {
		return nil, err
	}

	if req.FirstCommit != "" {
		// Before anything is stored: the approval of a peer's revision is only for
		// its review branch.
		if b, err := s.peerBinding(ctx, w.ID); err != nil {
			return nil, err
		} else if b != nil {
			return nil, errPeerFirstCommit()
		}
	}

	if req.FieldsPatch != nil {
		// Check the fields against every step the approval may advance
		// the item to before changing anything.
		next := *w
		if next.Fields, err = domain.MergeFields(w.Fields, req.FieldsPatch); err != nil {
			return nil, err
		}
		if err := s.checkPatchKeepsSubject(ctx, currentStep, subject, w, &next); err != nil {
			return nil, err
		}
		for _, stepID := range append([]string{currentStep.ID}, approvalTargets(tmpl, currentStep)...) {
			if err := CheckTimedWake(tmpl, &next, stepID); err != nil {
				return nil, err
			}
		}
		if w, err = s.store.PatchWorkItem(ctx, w.ID, &domain.WorkItemPatch{FieldsPatch: req.FieldsPatch}); err != nil {
			return nil, err
		}
		s.syncItemSchedules(ctx, tmpl, w, false)
	}

	a := &domain.Approval{
		ID:         newID("apr"),
		WorkItemID: w.ID,
		StepID:     w.CurrentStepID,
		AgentID:    approver,
		OnBehalfOf: onBehalfOf(approver, req.AgentID),
		Decision:   domain.ApprovalDecisionApproved,
		Comment:    req.Comment,

		ApproverKind:      req.Approver.Kind,
		ApproverPrincipal: req.Approver.Principal,
		Signature:         req.Signature,
	}
	if subject != nil {
		a.SubjectID, a.SubjectDigest = subject.ID, subject.Digest
	}
	if err := s.store.RecordApproval(ctx, a); err != nil {
		return nil, err
	}
	s.hintDecision(inst, a)
	defer s.emitGateRuleEvent(ctx, inst, tmpl, a)

	if err := s.advanceApproved(ctx, gateAdvance{tmpl: tmpl, inst: inst, step: currentStep, itemID: w.ID, req: req,
		subject: subject, subjectID: a.SubjectID, explicit: explicit}); err != nil {
		return nil, err
	}
	// The item may have moved: a caller that hangs up must not lose the record.
	ctx = context.WithoutCancel(ctx)

	if inst.TemplateID == BuiltinAccessRequestTemplateID || boolField(w.Fields, "access_request") {
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type:       domain.AuditEventAccessRequestApproved,
			AgentID:    approver,
			WorkflowID: w.InstanceID,
			Payload: mustMarshalJSON(auditActor(map[string]any{
				"work_item_id": w.ID,
				"approver":     approver,
				"requester":    stringField(w.Fields, "requester"),
				"target_repo":  stringField(w.Fields, "target_repo"),
				"scope":        stringField(w.Fields, "scope"),
				"comment":      req.Comment,
			}, approver, req.AgentID)),
		})
	}

	return s.store.GetWorkItem(ctx, w.ID)
}

// gateAdvance is an item at a gate that may have all it needs to go on.
type gateAdvance struct {
	tmpl   *domain.WorkflowTemplate
	inst   *domain.WorkflowInstance
	step   *domain.Step
	itemID string
	// req is the approval that may open the gate.
	req       ApproveRequest
	subject   *domain.GateSubject
	subjectID string
	explicit  *domain.Transition
}

// advanceApproved moves an item out of its gate if its approvals, and the
// ceremony that the gate may wait for, allow it.
func (s *Service) advanceApproved(ctx context.Context, g gateAdvance) error {
	tmpl, inst, currentStep, req, subject, explicit := g.tmpl, g.inst, g.step, g.req, g.subject, g.explicit
	approver := firstNonEmpty(req.CallerID, req.AgentID)
	actor := domain.GuardActor{AgentID: approver, Groups: req.Groups}

	// Concurrent approvals of the item take turns deciding the auto-advance,
	// and each reads the item again: one that finds it gone from the gate
	// (another approval moved it) is stored but moves nothing. Across
	// daemons the step move's compare-and-swap below does the same.
	unlock := s.lockItemAdvance(g.itemID)
	defer unlock()
	w, err := s.store.GetWorkItem(ctx, g.itemID)
	if err != nil {
		return err
	}

	// Auto-advance when approval threshold is met.
	// Handles both mode=any and mode=unanimous.
	if currentStep.Approval != nil && w.CurrentStepID == currentStep.ID {
		approvals, err := s.stepApprovals(ctx, tmpl, w)
		if err != nil {
			return err
		}
		approvedCount, rejectionCount := tallyDecisions(approvals)

		shouldAdvance := false
		switch currentStep.Approval.Mode {
		case domain.ApprovalModeAny:
			shouldAdvance = approvedCount >= currentStep.Approval.RequiredApprovers
		case domain.ApprovalModeUnanimous:
			// All required approvers must approve and no one may have rejected.
			shouldAdvance = approvedCount >= currentStep.Approval.RequiredApprovers && rejectionCount == 0
		}
		if shouldAdvance && subject != nil {
			// The item may have entered the gate again since the approval was
			// checked: then the approvals counted above are for another
			// subject, which this one must not carry out.
			cur, err := s.currentSubject(ctx, currentStep, w)
			if err != nil {
				return recordedBut("approval recorded but auto-advance blocked", err)
			}
			shouldAdvance = cur.ID == subject.ID
			if shouldAdvance && subject.Kind == domain.GateKindWorkItemContent {
				changed, err := s.subjectChanged(ctx, currentStep, subject, w)
				if err != nil {
					return recordedBut("approval recorded but auto-advance blocked", err)
				}
				shouldAdvance = !changed
			}
		}
		if shouldAdvance && subject != nil && subject.Kind == domain.GateKindCeremony {
			// Approvals never stand in for the ceremony.
			if shouldAdvance, err = s.store.CeremonyGateReady(ctx, w.ID, currentStep.ID, subject.Action[domain.CeremonyGateRevision]); err != nil {
				return recordedBut("approval recorded but auto-advance blocked", err)
			}
		}

		if shouldAdvance {
			// Select the forward (approval) transition.
			// Skip the designated rejection branch (if configured).
			// Among remaining candidates, prefer the first one whose guard passes.
			// Fall back to highest-position destination when no guards are set.
			rejectionStepID := currentStep.Approval.RejectionStepID

			// Build guard context for evaluating transition guards.
			guardCtx := domain.GuardContext{
				Item:  s.guardItem(ctx, w, itemFields(w)),
				Actor: actor,
				Approval: domain.GuardApproval{
					Count:      approvedCount,
					Rejections: rejectionCount,
				},
			}

			// Build a step position index for fallback tie-breaking.
			stepPos := make(map[string]int, len(tmpl.Steps))
			for i := range tmpl.Steps {
				stepPos[tmpl.Steps[i].ID] = tmpl.Steps[i].Position
			}

			var chosen *domain.Transition
			if explicit != nil {
				if err := s.evaluators.EvaluateGuard(explicit.Guard, guardCtx); err != nil {
					return recordedBut("approval recorded but auto-advance blocked", err)
				}
				chosen = explicit
			}
			for i := range tmpl.Transitions {
				if explicit != nil {
					break
				}
				tr := &tmpl.Transitions[i]
				if tr.FromStepID != w.CurrentStepID || closesWithoutPublishing(tmpl, tr.ID) || domain.IsSlotRef(tr.RequiredRoleID) {
					continue
				}
				if rejectionStepID != "" && tr.ToStepID == rejectionStepID {
					continue
				}
				if tr.Guard != "" {
					if err := s.evaluators.EvaluateGuard(tr.Guard, guardCtx); err != nil {
						// Guard fails or is invalid — skip this candidate.
						continue
					}
					// Guard passes: prefer guard-matched transitions over unguarded ones.
					chosen = tr
					break
				}
				// Unguarded fallback: pick highest-position destination.
				if chosen == nil || (chosen.Guard == "" && stepPos[tr.ToStepID] > stepPos[chosen.ToStepID]) {
					chosen = tr
				}
			}

			var movedAt time.Time
			if chosen != nil {
				if goesForward(tmpl, chosen) || publishes(tmpl, chosen.ID) {
					if err := s.requireApprovals(ctx, w.ID); err != nil {
						return recordedBut("approval recorded but auto-advance blocked", err)
					}
				}
				if err := refuseIceboxStart(tmpl, w, chosen.ToStepID); err != nil {
					return recordedBut("approval recorded but auto-advance blocked", err)
				}
				if err := s.refuseOverMaxWIP(ctx, tmpl, inst, w, chosen.ToStepID); err != nil {
					return recordedBut("approval recorded but auto-advance blocked", err)
				}
				// Blocking hooks (publish_branch/open_pr) run before the
				// step change commits. On failure the approval stays
				// recorded and the item stays at the gate; approving again
				// retries the auto-advance.
				ov := hookOverrides{actor: approver, principal: req.Approver, caller: req.Actor, firstCommit: req.FirstCommit}
				if req.FirstCommit != "" && !transitionHasAction(tmpl, chosen.ID, "publish_branch") {
					return recordedBut("approval recorded but auto-advance blocked", fmt.Errorf("%w: first_commit is only for a step that publishes", domain.ErrValidation))
				}
				if transitionHasAction(tmpl, chosen.ID, domain.HookActionPromoteRelease) {
					// Refuse what would stop the move before the release is live.
					if err := CheckTimedWake(tmpl, w, chosen.ToStepID); err != nil {
						return recordedBut("approval recorded but auto-advance blocked", err)
					}
					// A caller that hangs up must not leave a release without
					// its record.
					ctx = context.WithoutCancel(ctx)
					ov.release = &approvedRelease{subject: subject, approvals: approvals}
				}
				if err := s.runPreCommitHooks(ctx, tmpl, inst, w, chosen.ID, ov); err != nil {
					return recordedBut("approval recorded but auto-advance blocked", err)
				}
				moveCtx := withGateDecision(ctx, gateDecision{actor: approver, decision: domain.GateCardApprove, transitionID: chosen.ID, subjectID: g.subjectID})
				movedAt = domain.NormalizeTimestamp(time.Now())
				err := s.moveItem(moveCtx, tmpl, inst, w, chosen.ToStepID)
				switch {
				case errors.Is(err, domain.ErrStaleWrite):
					// Another decision moved the item first: this
					// approval stays recorded and moves nothing.
					chosen = nil
				case errors.Is(err, domain.ErrMaxWIP):
					return recordedBut("approval recorded but auto-advance blocked", err)
				case err != nil:
					return err
				}
			}
			if chosen != nil {
				h := &domain.TransitionHistory{
					ID:           newID("th"),
					WorkItemID:   w.ID,
					FromStepID:   currentStep.ID,
					ToStepID:     chosen.ToStepID,
					TransitionID: chosen.ID,
					TriggeredBy:  approver,
					OnBehalfOf:   onBehalfOf(approver, req.AgentID),
					Reason:       "auto-advance on approval threshold",

					PrincipalKind: req.Approver.Kind,
					Principal:     req.Approver.Principal,
					Timestamp:     movedAt,
				}
				if err := s.store.RecordTransition(ctx, h); err != nil {
					return err
				}
				s.fireTransitionHooks(ctx, tmpl, inst, w, h)
			}
		}
	}
	return nil
}

// recordedButError is returned when an approval or rejection was recorded
// but the item could not move. Its message is unchanged from before.
type recordedButError struct {
	msg string
	err error
}

func (e *recordedButError) Error() string { return e.msg + ": " + e.err.Error() }
func (e *recordedButError) Unwrap() error { return e.err }

func recordedBut(msg string, err error) error { return &recordedButError{msg: msg, err: err} }

// IsRecordedButBlocked reports whether err means the approval or rejection
// was recorded although the item did not move.
func IsRecordedButBlocked(err error) bool {
	var e *recordedButError
	return errors.As(err, &e)
}

// approvalCounts counts the different approvers and rejecters of an item at its
// current step, with the decision next (nil for none) as if it was recorded.
func (s *Service) approvalCounts(ctx context.Context, tmpl *domain.WorkflowTemplate, w *domain.WorkItem, next *domain.Approval) (approved, rejected int, err error) {
	approvals, err := s.stepApprovals(ctx, tmpl, w)
	if err != nil {
		return 0, 0, err
	}
	if next != nil {
		next.Timestamp = time.Now()
		approvals = append(slices.Clone(approvals), next)
	}
	approved, rejected = tallyDecisions(approvals)
	return approved, rejected, nil
}

// approvalCandidates are the gate's outgoing transitions an approval may
// take: not closing without publishing, not to the rejection step.
func approvalCandidates(tmpl *domain.WorkflowTemplate, step *domain.Step) []*domain.Transition {
	var out []*domain.Transition
	for i := range tmpl.Transitions {
		tr := &tmpl.Transitions[i]
		if tr.FromStepID != step.ID || closesWithoutPublishing(tmpl, tr.ID) {
			continue
		}
		if step.Approval != nil && step.Approval.RejectionStepID != "" && tr.ToStepID == step.Approval.RejectionStepID {
			continue
		}
		out = append(out, tr)
	}
	return out
}

// checkApprover refuses, with ErrGuardDenied, an approver the gate's
// transitions deny, before the approval is recorded. With transitionID it
// returns that transition, which must be an approval candidate whose guard
// passes for the approver. Without, once this approval would meet the
// threshold, it refuses when every candidate's guard fails and one of them
// looks at the actor (guards on approval counts alone keep their old
// behaviour: the approval is recorded and the item stays).
func (s *Service) checkApprover(ctx context.Context, tmpl *domain.WorkflowTemplate, step *domain.Step, w *domain.WorkItem, actor domain.GuardActor, who Approver, transitionID string) (*domain.Transition, error) {
	candidates := approvalCandidates(tmpl, step)
	var explicit *domain.Transition
	if transitionID != "" {
		if tr := findTransition(tmpl, transitionID); tr != nil && slices.Contains(candidates, tr) {
			explicit = tr
		}
		if explicit == nil {
			return nil, fmt.Errorf("%w: %s is not an approval transition of step %s", domain.ErrInvalidTransition, transitionID, step.Key)
		}
	}
	if explicit != nil {
		if err := domain.RequireFilled(explicit.RequiredRoleID); err != nil {
			return nil, err
		}
	} else if len(candidates) > 0 {
		first := candidates[0]
		candidates = slices.DeleteFunc(candidates, func(tr *domain.Transition) bool { return domain.IsSlotRef(tr.RequiredRoleID) })
		if len(candidates) == 0 {
			return nil, domain.RequireFilled(first.RequiredRoleID)
		}
	}
	approved, rejected, err := s.approvalCounts(ctx, tmpl, w, &domain.Approval{AgentID: actor.AgentID, Decision: domain.ApprovalDecisionApproved,
		ApproverKind: who.Kind, ApproverPrincipal: who.Principal})
	if err != nil {
		return nil, err
	}
	gctx := domain.GuardContext{
		Item:     s.guardItem(ctx, w, itemFields(w)),
		Actor:    actor,
		Approval: domain.GuardApproval{Count: approved, Rejections: rejected},
	}
	if explicit != nil {
		if err := s.evaluators.EvaluateGuard(explicit.Guard, gctx); err != nil {
			return nil, err
		}
		return explicit, nil
	}
	a := step.Approval
	if a == nil || len(candidates) == 0 {
		return nil, nil
	}
	switch a.Mode {
	case domain.ApprovalModeAny:
	case domain.ApprovalModeUnanimous:
		if rejected > 0 {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if approved < a.RequiredApprovers {
		return nil, nil
	}
	actorGuard := false
	for _, tr := range candidates {
		if tr.Guard == "" || s.evaluators.EvaluateGuard(tr.Guard, gctx) == nil {
			return nil, nil
		}
		actorGuard = actorGuard || strings.Contains(tr.Guard, "actor")
	}
	if actorGuard {
		return nil, fmt.Errorf("%w: %s may not approve this gate", domain.ErrGuardDenied, actor.AgentID)
	}
	return nil, nil
}

// refuseSelfApproval refuses when any of ids is the item's requester.
func refuseSelfApproval(w *domain.WorkItem, ids ...string) error {
	requester := stringField(w.Fields, "requester")
	for _, id := range ids {
		if requester != "" && strings.EqualFold(requester, strings.TrimSpace(id)) {
			return fmt.Errorf("%w: self-approval is not permitted", domain.ErrPermissionDenied)
		}
	}
	return nil
}

// refuseOwnApproval is refuseSelfApproval for everything the directory calls the
// approver.
func (s *Service) refuseOwnApproval(ctx context.Context, w *domain.WorkItem, who Approver, names ...string) error {
	if who.Principal != "" {
		names = append(names, who.Principal)
	}
	return refuseSelfApproval(w, s.CallerAliases(ctx, names)...)
}

// RefusesSelfApproval reports whether a gate of tmpl refuses the approval of an
// item's requester. The requester field of its items then decides who may
// approve, so clients must not choose it.
func RefusesSelfApproval(tmpl *domain.WorkflowTemplate) bool {
	return tmpl != nil && slices.ContainsFunc(tmpl.Steps, func(st domain.Step) bool {
		return st.Approval != nil && st.Approval.NoSelfApproval
	})
}

// CheckRequesterKept refuses a client's patch that changes or removes the
// requester of an item whose template refuses self-approval.
func (s *Service) CheckRequesterKept(ctx context.Context, id string, patch *domain.WorkItemPatch) error {
	if patch.Fields == nil && patch.FieldsPatch == nil {
		return nil
	}
	w, err := s.store.GetWorkItem(ctx, id)
	if err != nil {
		return err
	}
	requester := stringField(w.Fields, "requester")
	if requester == "" {
		return nil
	}
	tmpl, err := s.itemTemplate(ctx, w)
	if err != nil {
		return err
	}
	if !RefusesSelfApproval(tmpl) {
		return nil
	}
	fields := w.Fields
	if patch.Fields != nil {
		fields = patch.Fields
	}
	if patch.FieldsPatch != nil {
		if fields, err = domain.MergeFields(fields, patch.FieldsPatch); err != nil {
			return err
		}
	}
	if !strings.EqualFold(stringField(fields, "requester"), requester) {
		return fmt.Errorf("%w: the requester of this item cannot be changed, because its template refuses self-approval", domain.ErrPermissionDenied)
	}
	return nil
}

// RejectItem records a rejection for a work item at a gate step and routes
// the item to the configured rejection step (if any). Returns the updated
// work item. Errors:
//   - domain.ErrNotFound if the work item does not exist
//   - domain.ErrNotAtGateStep if the item is not currently at a gate step
//   - domain.ErrSignatureRequired if the gate requires a signature and req has none
func (s *Service) RejectItem(ctx context.Context, req RejectRequest) (*domain.WorkItem, error) {
	// A rejection waits for an approval that is moving the item, so that it
	// never sends back an item whose release is just going live.
	defer s.lockItemAdvance(req.WorkItemID)()
	w, err := s.store.GetWorkItem(ctx, req.WorkItemID)
	if err != nil {
		return nil, err
	}

	currentStep, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, err
	}
	if currentStep == nil || currentStep.Type != domain.StepTypeGate {
		if currentStep != nil {
			if hint := reviewReworkHint(tmpl, currentStep.ID); hint != "" {
				return nil, fmt.Errorf("%w: %s", domain.ErrNotAtGateStep, hint)
			}
		}
		return nil, domain.ErrNotAtGateStep
	}

	if err := checkSignature(currentStep, req.Signature); err != nil {
		return nil, err
	}

	rejecter := firstNonEmpty(req.CallerID, req.AgentID)

	rejTr, err := s.checkRejection(ctx, tmpl, currentStep, w, req)
	if err != nil {
		return nil, err
	}

	a := &domain.Approval{
		ID:         newID("apr"),
		WorkItemID: w.ID,
		StepID:     w.CurrentStepID,
		AgentID:    rejecter,
		OnBehalfOf: onBehalfOf(rejecter, req.AgentID),
		Decision:   domain.ApprovalDecisionRejected,
		Comment:    req.Comment,

		ApproverKind:      req.Approver.Kind,
		ApproverPrincipal: req.Approver.Principal,
		Signature:         req.Signature,
	}
	// An item without a saved subject can still be rejected: that is how it
	// gets one.
	switch subject, err := s.currentSubject(ctx, currentStep, w); {
	case errors.Is(err, domain.ErrGateSubjectRefused):
	case err != nil:
		return nil, err
	case subject != nil:
		a.SubjectID, a.SubjectDigest = subject.ID, subject.Digest
	}
	if err := s.store.RecordApproval(ctx, a); err != nil {
		return nil, err
	}
	s.hintDecision(inst, a)
	defer s.emitGateRuleEvent(ctx, inst, tmpl, a)

	// Route to rejection step if configured.
	if currentStep.Approval != nil && currentStep.Approval.RejectionStepID != "" {
		fromStepID := w.CurrentStepID
		if err := s.refuseOverMaxWIP(ctx, tmpl, inst, w, currentStep.Approval.RejectionStepID); err != nil {
			return nil, recordedBut("rejection recorded but routing blocked", err)
		}
		if rejTr != nil {
			if err := s.runPreCommitHooks(ctx, tmpl, inst, w, rejTr.ID, hookOverrides{}); err != nil {
				return nil, recordedBut("rejection recorded but routing blocked", err)
			}
		}
		moveCtx := withGateDecision(ctx, gateDecision{actor: rejecter, decision: domain.GateCardReject})
		if rejTr != nil {
			moveCtx = withGateDecision(ctx, gateDecision{actor: rejecter, decision: domain.GateCardReject, transitionID: rejTr.ID})
		}
		movedAt := domain.NormalizeTimestamp(time.Now())
		if err := s.moveItem(moveCtx, tmpl, inst, w, currentStep.Approval.RejectionStepID); errors.Is(err, domain.ErrMaxWIP) {
			return nil, recordedBut("rejection recorded but routing blocked", err)
		} else if err != nil {
			return nil, err
		}
		if rejTr != nil {
			h := &domain.TransitionHistory{
				ID:           newID("th"),
				WorkItemID:   w.ID,
				FromStepID:   fromStepID,
				ToStepID:     currentStep.Approval.RejectionStepID,
				TransitionID: rejTr.ID,
				TriggeredBy:  rejecter,
				OnBehalfOf:   onBehalfOf(rejecter, req.AgentID),
				Reason:       "rejected: " + req.Comment,

				PrincipalKind: req.Approver.Kind,
				Principal:     req.Approver.Principal,
				Timestamp:     movedAt,
			}
			if err := s.store.RecordTransition(ctx, h); err != nil {
				return nil, err
			}
			s.fireTransitionHooks(ctx, tmpl, inst, w, h)
		}
	}

	if inst.TemplateID == BuiltinAccessRequestTemplateID || boolField(w.Fields, "access_request") {
		s.recordAudit(ctx, inst, domain.AuditEvent{
			Type:       domain.AuditEventAccessRequestRejected,
			AgentID:    rejecter,
			WorkflowID: w.InstanceID,
			Payload: mustMarshalJSON(auditActor(map[string]any{
				"work_item_id": w.ID,
				"approver":     rejecter,
				"requester":    stringField(w.Fields, "requester"),
				"target_repo":  stringField(w.Fields, "target_repo"),
				"comment":      req.Comment,
			}, rejecter, req.AgentID)),
		})
	}

	return s.store.GetWorkItem(ctx, w.ID)
}

// HandleGitHubPRState reconciles a work item with an authoritative GitHub PR
// snapshot (from POST /v1/webhooks/github or outbound polling). When the PR is
// merged and the workflow instance explicitly opts in via github config
// auto_close_on_pr_merge=true, the work item transitions to Done recording
// triggeredBy in transition_history and the audit sink. Unmerged closes update
// metadata without closing the work item.
func (s *Service) HandleGitHubPRState(ctx context.Context, workItemID string, pr *domain.ForgePullRequest, triggeredBy string) (*domain.WorkItem, bool, error) {
	if pr == nil {
		return nil, false, fmt.Errorf("%w: pull request snapshot is required", domain.ErrValidation)
	}
	w, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, err
	}
	_, tmpl, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, false, err
	}

	ghCfg := instanceConfig(inst, "github")
	fields := decodeFieldsMap(w.Fields)
	newlyMerged := pr.Merged && !boolField(w.Fields, "github_pr_merged")
	if pr.Number > 0 {
		fields["github_pr_number"] = pr.Number
	}
	if pr.URL != "" {
		fields["github_pr_url"] = pr.URL
	}
	if pr.State != "" {
		fields["github_pr_state"] = pr.State
	}
	fields["github_pr_merged"] = pr.Merged
	if pr.HeadSHA != "" {
		fields["github_pr_head_sha"] = pr.HeadSHA
	}
	if pr.Merged && pr.MergeSHA != "" {
		fields["github_pr_merge_sha"] = pr.MergeSHA
	}
	if err := s.saveItemFields(ctx, w, fields); err != nil {
		return nil, false, err
	}

	if newlyMerged {
		s.flagUnapprovedMerge(ctx, inst, w, pr, triggeredBy)
	}

	if pr.Number > 0 {
		if repo := firstNonEmpty(stringField(w.Fields, "github_repo"), ghCfg.Repo); repo != "" {
			_ = s.store.UpsertExternalLink(ctx, &domain.ExternalLink{
				WorkItemID:  w.ID,
				ServiceType: "pull_request",
				Adapter:     "github",
				ExternalID:  fmt.Sprintf("%s#%d", repo, pr.Number),
				URL:         pr.URL,
			})
		}
	}

	transitioned := false
	if pr.Merged && ghCfg.AutoCloseOnPRMerge {
		tr := findCloseTransition(tmpl, w.CurrentStepID, ghCfg.CloseTransitionKey)
		if tr == nil {
			// Merged while out for rework: the item closes from where it is.
			if tr, err = s.reworkMergeTransition(ctx, tmpl, w, ghCfg.CloseTransitionKey); err != nil {
				return nil, false, err
			}
		}
		if tr != nil {
			// A merge is no approval: not at a gate that needs certain people,
			// and not of the items this one depends on.
			at := findStep(tmpl, w.CurrentStepID)
			if pinsIdentity(at) || pinnedGate(at) && at.Approval.RequiredApprovers > 1 {
				log.Warn("github pr merged, but the item waits for its approvers", "work_item", w.ID, "step", at.Key)
				tr = nil
			} else if err := s.requireApprovals(ctx, w.ID); err != nil {
				log.Warn("github pr merged, but the item stays", "work_item", w.ID, "err", err)
				tr = nil
			}
		}
		if tr != nil && waitsForCeremony(tmpl, w.CurrentStepID) {
			log.Warn("github pr merged, but the item waits for a hardware-key ceremony", "work_item", w.ID)
			tr = nil
		}
		if tr != nil {
			if err := s.runPreCommitHooks(ctx, tmpl, inst, w, tr.ID, hookOverrides{}); err != nil {
				log.Warn("github pr merged but close transition blocked", "work_item", w.ID, "err", err)
				tr = nil
			}
		}
		if tr != nil {
			fromStep := w.CurrentStepID
			stopWorker := fromStep != tr.FromStepID
			movedAt := domain.NormalizeTimestamp(time.Now())
			if err := s.moveItem(withGateDecision(ctx, gateDecision{actor: triggeredBy, transitionID: tr.ID}), tmpl, inst, w, tr.ToStepID); err != nil {
				return nil, false, err
			}
			actor := strings.TrimSpace(triggeredBy)
			if actor == "" {
				actor = "system:github-sync"
			}
			h := &domain.TransitionHistory{
				ID:           newID("th"),
				WorkItemID:   w.ID,
				FromStepID:   fromStep,
				ToStepID:     tr.ToStepID,
				TransitionID: tr.ID,
				TriggeredBy:  actor,
				Reason:       fmt.Sprintf("GitHub PR #%d merged", pr.Number),
				Timestamp:    movedAt,
			}
			merger := s.flowMerger(ctx, w.ID, pr)
			h.PrincipalKind, h.Principal = merger.Kind, merger.Principal
			if err := s.store.RecordTransition(ctx, h); err != nil {
				return nil, false, err
			}
			s.fireTransitionHooks(ctx, tmpl, inst, w, h)
			if stopWorker {
				s.reconcileWorkerMove(tmpl, inst, w, fromStep, tr.ToStepID, tr.ID)
			}
			if err := s.store.DeletePRRework(ctx, w.ID); err != nil {
				log.Warn("could not remove the rework record of a merged item", "work_item", w.ID, "err", err)
			}
			transitioned = true
		}
	}

	s.recordAudit(ctx, inst, domain.AuditEvent{
		Type:       domain.AuditEventGitHubPRSynced,
		AgentID:    triggeredBy,
		WorkflowID: w.InstanceID,
		Payload: mustMarshalJSON(map[string]any{
			"work_item_id": w.ID,
			"pr_number":    pr.Number,
			"state":        pr.State,
			"merged":       pr.Merged,
			"transitioned": transitioned,
		}),
	})

	updated, err := s.store.GetWorkItem(ctx, w.ID)
	if err != nil {
		return nil, transitioned, err
	}
	return updated, transitioned, nil
}

// SyncGitHubPullRequest reads the work item's linked GitHub pull request (via
// Combine's upstream PR API when configured, else the GitHub adapter) and reconciles its state via HandleGitHubPRState. Success
// clears a last_hook_error left by a failed merge.
func (s *Service) SyncGitHubPullRequest(ctx context.Context, workItemID, triggeredBy string) (*domain.WorkItem, bool, error) {
	if s.forges == nil {
		return nil, false, fmt.Errorf("%w: github adapter not configured", domain.ErrRuntimeUnavailable)
	}
	w, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return nil, false, err
	}
	_, _, inst, err := s.loadCurrentContext(ctx, w)
	if err != nil {
		return nil, false, err
	}
	access, err := s.upstreamPRAccess(inst, w)
	if err != nil {
		return nil, false, err
	}
	repo, num, ok := resolveLinkedNumber(ctx, s.store, inst, w, "github", "pull_request")
	if !ok {
		return nil, false, fmt.Errorf("%w: work item %q has no linked GitHub pull request", domain.ErrNotFound, workItemID)
	}
	pr, err := access.get(ctx, repo, num)
	if err != nil {
		return nil, false, err
	}
	mergeErr := mergeHookError(w)
	updated, transitioned, err := s.HandleGitHubPRState(ctx, workItemID, pr, triggeredBy)
	if err != nil || mergeErr == "" || stringField(updated.Fields, "last_hook_error") != mergeErr {
		return updated, transitioned, err
	}
	updated, err = s.store.PatchWorkItem(ctx, workItemID, &domain.WorkItemPatch{
		FieldsPatch: map[string]json.RawMessage{"last_hook_error": nil},
	})
	return updated, transitioned, err
}

func findCloseTransition(tmpl *domain.WorkflowTemplate, currentStepID, configuredKey string) *domain.Transition {
	if tmpl == nil {
		return nil
	}
	wantKey := strings.TrimSpace(configuredKey)
	if wantKey == "" {
		wantKey = "merge_close"
	}
	stepKeys := make(map[string]string, len(tmpl.Steps))
	for _, st := range tmpl.Steps {
		stepKeys[st.ID] = st.Key
	}
	for i := range tmpl.Transitions {
		tr := &tmpl.Transitions[i]
		if tr.FromStepID != currentStepID || closesWithoutPublishing(tmpl, tr.ID) {
			continue
		}
		if tr.Key == wantKey {
			return tr
		}
	}
	if strings.TrimSpace(configuredKey) == "" {
		for i := range tmpl.Transitions {
			tr := &tmpl.Transitions[i]
			if tr.FromStepID == currentStepID && stepKeys[tr.ToStepID] == "done" && !closesWithoutPublishing(tmpl, tr.ID) {
				return tr
			}
		}
	}
	return nil
}

// recordAudit returns the event as it was stored.
func (s *Service) recordAudit(ctx context.Context, inst *domain.WorkflowInstance, e domain.AuditEvent) domain.AuditEvent {
	_ = s.tryRecordAudit(ctx, inst, &e)
	return e
}

// tryRecordAudit is recordAudit for an event that Flow has to find again.
func (s *Service) tryRecordAudit(ctx context.Context, inst *domain.WorkflowInstance, e *domain.AuditEvent) error {
	if s.store == nil {
		return nil
	}
	if inst != nil && inst.ProjectID != "" && e.Project == "" {
		if p, err := s.store.GetProject(ctx, inst.ProjectID); err == nil && p != nil {
			e.Project = p.Name
		}
	}
	return s.store.RecordAuditEvent(ctx, e)
}

func (s *Service) loadCurrentContext(ctx context.Context, w *domain.WorkItem) (*domain.Step, *domain.WorkflowTemplate, *domain.WorkflowInstance, error) {
	inst, err := s.store.GetInstance(ctx, w.InstanceID)
	if err != nil {
		return nil, nil, nil, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, nil, inst, err
	}
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == w.CurrentStepID {
			return &tmpl.Steps[i], tmpl, inst, nil
		}
	}
	return nil, tmpl, inst, nil
}

// checkActorHasRole returns nil if agentID has roleID, domain.ErrPermissionDenied
// if they do not, or a wrapped error if Hive is unreachable.
func (s *Service) checkActorHasRole(ctx context.Context, agentID, roleID string) error {
	if err := domain.RequireFilled(roleID); err != nil {
		return err
	}
	roles, err := s.identity.GetAgentRoles(ctx, agentID)
	if err != nil {
		return fmt.Errorf("resolve actor roles: %w", err)
	}
	for _, r := range roles {
		if r.ID == roleID {
			return nil
		}
	}
	return domain.ErrPermissionDenied
}

// findTransition returns the transition of tmpl that ref names: by ID, or else
// by its key (unique within the template).
func findTransition(tmpl *domain.WorkflowTemplate, ref string) *domain.Transition {
	for i := range tmpl.Transitions {
		if tmpl.Transitions[i].ID == ref {
			return &tmpl.Transitions[i]
		}
	}
	for i := range tmpl.Transitions {
		if ref != "" && tmpl.Transitions[i].Key == ref {
			return &tmpl.Transitions[i]
		}
	}
	return nil
}
