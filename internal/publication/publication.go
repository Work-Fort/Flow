// SPDX-License-Identifier: Apache-2.0

// Package publication publishes the change of a work item through Combine, and
// follows what becomes of it (workfort.flow.v1/publication.proto). Flow has no
// credentials for a forge.
package publication

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/wiremap"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	codeInvalid      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT
	codeConsent      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	codeStale        = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_POLICY_REVISION_STALE
	codeMergeDenied  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
	codeInProgress   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS
	codeUnknown      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	detailNotOpened  = "Branch published, PR not opened."
	detailFirstPush  = "Published as the first commit of the default branch."
	detailUnknownOut = "The answer was lost. Flow asks Combine what happened."
)

// Service publishes changes and repeats revocations until they are confirmed.
type Service struct {
	store   domain.Store
	actions domain.WorkflowActions
	teams   domain.TeamDirectory
	kick    chan struct{}
	check   func(ctx context.Context, workItemID string, a domain.PublicationApproval) error
}

// New returns a Service. Without actions nothing can be published and
// revocations stay pending. teams may be nil.
func New(store domain.Store, actions domain.WorkflowActions, teams domain.TeamDirectory) *Service {
	return &Service{store: store, actions: actions, teams: teams, kick: make(chan struct{}, 1)}
}

// WithCheck sets what can still stop a publication before anything of it goes
// out, also when it is retried later. Returns s for chaining.
func (s *Service) WithCheck(check func(ctx context.Context, workItemID string, a domain.PublicationApproval) error) *Service {
	s.check = check
	return s
}

// Change is what somebody reviewed and wants to publish.
type Change = workflow.PublicationChange

var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ContentSHA256 is the hash an approval and Combine use for the text of a pull
// request.
func ContentSHA256(title, body string) string {
	sum := sha256.Sum256([]byte(title + "\n" + body))
	return hex.EncodeToString(sum[:])
}

// checkPolicies decides whether what approval says may be published now.
func checkPolicies(approval *domain.PublicationApproval, kind string) domain.PublicationPolicyCheck {
	return func(p *domain.PublicationPolicy, m *domain.InstanceMergePolicy) error {
		a := domain.PublicationApproval{}
		if approval != nil {
			a = *approval
		}
		if !p.ConsentRevokedAt.IsZero() {
			return provisioning.Errorf(codeConsent, "the consent to publish was revoked")
		}
		t := p.Target
		if t == nil || p.PublishGrantID == "" {
			return provisioning.Errorf(codeConsent, "publishing is off for this instance")
		}
		if p.Revision != a.PolicyRevision {
			return provisioning.Errorf(codeStale, "the publication policy changed since the approval; approve the change again")
		}
		person := a.ApprovedByKind == domain.ActingPrincipalHuman
		if !person && p.ApprovalMode != domain.PublicationApprovalLeadReviewed {
			return provisioning.Errorf(codeConsent, "a person has to approve each change")
		}
		if a.BaseRef != t.UpstreamBaseRef {
			return provisioning.Errorf(codeStale, "the target changed since the approval")
		}
		mp := domain.MergePolicyUnspecified
		if m != nil {
			mp = m.MergePolicy
		}
		if t.ForkRepoID != "" && (!t.ForkVerified || mp != domain.MergePolicyUpstreamOnly) {
			return provisioning.Errorf(codeMergeDenied, "publishing to a fork needs a verified fork and MERGE_POLICY_UPSTREAM_ONLY")
		}
		if t.ForkRepoID == "" && mp == domain.MergePolicyUpstreamOnly {
			return provisioning.Errorf(codeMergeDenied, "no branch of the upstream may be written")
		}
		if kind != domain.PublicationPush {
			return nil
		}
		if !a.CreateDefaultBranch {
			if a.HeadBranch == t.UpstreamBaseRef {
				return provisioning.Errorf(codeMergeDenied, "the default branch is never pushed")
			}
			return nil
		}
		switch {
		case t.ForkRepoID != "":
			return provisioning.Errorf(codeMergeDenied, "the default branch of a fork is never created")
		case a.HeadBranch != t.UpstreamBaseRef:
			return provisioning.Errorf(codeInvalid, "only the default branch can be created this way")
		case mp == domain.MergePolicyLeadApproves, mp == domain.MergePolicyHumanOnly && person:
			return nil
		}
		return provisioning.Errorf(codeMergeDenied, "the merge policy doesn't allow a push to the default branch")
	}
}

// Approve records that actor, who reviewed exactly change, approves it. The
// caller checked that they may approve. An agent needs the standing consent and
// is the actor itself. Nothing leaves the fort yet.
func (s *Service) Approve(ctx context.Context, actor workflow.ActionActor, c Change) (*domain.WorkItemPublication, error) {
	if !fullSHA.MatchString(c.HeadSHA) || c.HeadBranch == "" || c.Title == "" {
		return nil, provisioning.Errorf(codeInvalid, "an approval needs the full commit SHA, the branch and a title")
	}
	item, err := s.store.GetWorkItem(ctx, c.WorkItemID)
	if err != nil {
		return nil, err
	}
	if err := s.verify(ctx, actor, item); err != nil {
		return nil, err
	}
	policy, err := s.store.GetPublicationPolicy(ctx, item.InstanceID)
	if err != nil {
		return nil, err
	}
	merge, err := s.store.GetMergePolicy(ctx, item.InstanceID)
	if err != nil {
		return nil, err
	}
	a := &domain.PublicationApproval{
		HeadSHA: c.HeadSHA, HeadBranch: c.HeadBranch, BaseRef: policy.TargetOrEmpty().UpstreamBaseRef, PolicyRevision: policy.Revision,
		PRTitle: c.Title, PRBody: c.Body, ContentSHA256: ContentSHA256(c.Title, c.Body),
		ApprovedByIssuer: actor.Issuer, ApprovedBySubject: actor.Subject, ApprovedByKind: actor.Kind(), ApprovedAt: time.Now().UTC(),
		CreateDefaultBranch: c.CreateDefaultBranch,
	}
	if err := checkPolicies(a, domain.PublicationPush)(policy, merge); err != nil {
		return nil, err
	}
	if err := s.checkApprover(ctx, item.InstanceID, a); err != nil {
		return nil, err
	}
	ops, err := s.store.ListUnsettledPublicationOperations(ctx)
	if err != nil {
		return nil, err
	}
	for _, op := range ops {
		if op.WorkItemID == item.ID {
			return nil, provisioning.Errorf(codeInProgress, "the last publication of this item isn't settled yet")
		}
	}
	p, version, err := s.store.GetItemPublication(ctx, item.ID)
	if errors.Is(err, domain.ErrNotFound) {
		p = &domain.WorkItemPublication{WorkItemID: item.ID}
	} else if err != nil {
		return nil, err
	}
	target := policy.TargetOrEmpty()
	switch {
	case p.State == domain.PublicationStateMerged, p.State == domain.PublicationStateClosed:
		return nil, fmt.Errorf("%w: the pull request of this item is not open any more", domain.ErrInvalidState)
	case p.PRNumber != nil && (p.Provider != target.Provider || p.UpstreamRepoID != target.UpstreamRepoID):
		return nil, provisioning.Errorf(codeStale, "the pull request of this item is in another repository")
	}
	if p.PublishedSHA != a.HeadSHA || p.ApprovalOrEmpty().HeadBranch != a.HeadBranch {
		p.PublishedSHA = ""
	}
	p.Approval, p.State, p.Detail = a, domain.PublicationStateApproved, ""
	p.Provider, p.UpstreamRepoID = target.Provider, target.UpstreamRepoID
	return p, s.store.PutItemPublication(ctx, p, version)
}

// verify checks that actor may act for item through Combine.
func (s *Service) verify(ctx context.Context, actor workflow.ActionActor, item *domain.WorkItem) error {
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	return actor.Verify(ctx, inst)
}

// checkApprover requires that the agent that approved a is a Lead of the project
// of the instance now, right before something is done in its name: it may have
// been removed since the approval. A person needs no assignment.
func (s *Service) checkApprover(ctx context.Context, instanceID string, a *domain.PublicationApproval) error {
	if a != nil && a.ApprovedByKind == domain.ActingPrincipalHuman {
		return nil
	}
	inst, err := s.store.GetInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	subject := ""
	if a != nil {
		subject = a.ApprovedBySubject
	}
	return workflow.CheckProjectLead(ctx, s.store, s.teams, inst, subject)
}

// Publish does what is left for the approved change: the push, then the pull
// request. They are separate operations, and the policies are checked before
// each. The answer shows how far it got; an error means it is not even known
// that.
func (s *Service) Publish(ctx context.Context, workItemID string) (*domain.WorkItemPublication, error) {
	p, _, err := s.store.GetItemPublication(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	if p.Approval == nil || p.State == domain.PublicationStateMerged || p.State == domain.PublicationStateClosed {
		return p, nil
	}
	if p.PublishedSHA != p.Approval.HeadSHA {
		if err := s.checkItem(ctx, p); err != nil {
			return nil, err
		}
		if p, err = s.run(ctx, p, domain.PublicationPush); err != nil {
			return nil, err
		}
	}
	if a := p.ApprovalOrEmpty(); p.PublishedSHA == "" || p.PublishedSHA != a.HeadSHA || p.PRNumber != nil || a.CreateDefaultBranch {
		return p, nil
	}
	if err := s.checkItem(ctx, p); err != nil {
		return nil, err
	}
	return s.run(ctx, p, domain.PublicationPullRequest)
}

func (s *Service) checkItem(ctx context.Context, p *domain.WorkItemPublication) error {
	if s.check == nil {
		return nil
	}
	return s.check(ctx, p.WorkItemID, p.ApprovalOrEmpty())
}

// actionID names one operation of one approval, the same for every try.
func actionID(p *domain.WorkItemPublication, kind string) (string, error) {
	fp, err := provisioning.Fingerprint(wiremap.PublicationApprovalToProto(p.Approval))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(kind + "\x00" + p.WorkItemID + "\x00" + fp))
	return "act_" + hex.EncodeToString(sum[:16]), nil
}

// request is the exact request of one operation. Only the field of its kind is set.
type request struct {
	push *domain.PublishForkBranchRequest
	open *domain.UpstreamPullRequestRequest
	text *domain.UpstreamPullRequestRequest
}

// encode returns r as it is stored: the ProtoJSON of what Combine gets.
func (r *request) encode() ([]byte, error) {
	if r.push != nil {
		return wire.Marshal(wiremap.PublishBranchToProto(r.push))
	}
	return wire.Marshal(wiremap.CreatePullRequestToProto(r.open))
}

// storedRequest is the reverse of encode.
func storedRequest(op *domain.PublicationOperation) (*request, error) {
	switch op.Kind {
	case domain.PublicationPush:
		m := &combinev1.PublishForkBranchRequest{}
		if err := wire.Unmarshal([]byte(op.Request), m); err != nil {
			return nil, err
		}
		return &request{push: wiremap.PublishBranchFromProto(m)}, nil
	case domain.PublicationPullRequest:
		m := &combinev1.CreateUpstreamPullRequestRequest{}
		if err := wire.Unmarshal([]byte(op.Request), m); err != nil {
			return nil, err
		}
		return &request{open: wiremap.CreatePullRequestFromProto(m)}, nil
	}
	return nil, fmt.Errorf("unknown publication operation %q", op.Kind)
}

// context says for whom r is.
func (r *request) context() domain.WorkflowActionContext {
	if r.push != nil {
		return r.push.Context
	}
	return r.open.Context
}

// newRequest builds the exact request of an operation.
func (s *Service) newRequest(ctx context.Context, p *domain.WorkItemPublication, item *domain.WorkItem, kind, action string) (*request, error) {
	instanceID := item.InstanceID
	inst, err := s.store.GetInstance(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	policy, err := s.store.GetPublicationPolicy(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	merge, err := s.store.GetMergePolicy(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	a, t := p.ApprovalOrEmpty(), policy.TargetOrEmpty()
	if err := checkPolicies(p.Approval, kind)(policy, merge); err != nil {
		return nil, err
	}
	// Older versions approved for agents with the issuer of a token.
	if workflow.CheckPrincipal(a.ApprovedByKind, a.ApprovedByIssuer, a.ApprovedBySubject) != nil {
		return nil, provisioning.Errorf(codeInvalid, "the approval doesn't say who gave it in a way that Combine accepts; approve the change again")
	}
	team, repo, err := s.combineTarget(ctx, inst)
	if err != nil {
		return nil, err
	}
	wctx := domain.WorkflowActionContext{
		ActorIssuer: a.ApprovedByIssuer, ActorSubject: a.ApprovedBySubject, ActorKind: a.ApprovedByKind,
		TeamID: team, InstanceID: instanceID, WorkItemID: p.WorkItemID, ActionID: action, PolicyRevision: a.PolicyRevision,
	}
	headRepo := t.ForkRepoID
	if headRepo == "" {
		headRepo = t.UpstreamRepoID
	}
	if kind == domain.PublicationPush {
		wctx.Target = domain.WorkflowActionTarget{Provider: t.Provider, RepoID: headRepo, BaseRef: a.HeadBranch, ExpectedHeadSHA: a.HeadSHA}
		return &request{push: &domain.PublishForkBranchRequest{Context: wctx, IdempotencyKey: action, RepoID: repo, SourceBranch: sourceBranch(item, a),
			PublishGrantID: policy.PublishGrantID, ExpectedGrantRevision: policy.PublishGrantRevision, CreateDefaultBranch: a.CreateDefaultBranch}}, nil
	}
	wctx.Target = domain.WorkflowActionTarget{Provider: t.Provider, RepoID: t.UpstreamRepoID, BaseRef: a.BaseRef, ExpectedHeadSHA: a.HeadSHA}
	req := &domain.UpstreamPullRequestRequest{Context: wctx, IdempotencyKey: action, RepoID: repo,
		PublishGrantID: policy.PublishGrantID, ExpectedGrantRevision: policy.PublishGrantRevision,
		Content: domain.UpstreamPullRequestContent{Title: a.PRTitle, Body: a.PRBody, ContentSHA256: a.ContentSHA256}}
	if kind == domain.PublicationText {
		req.Context.Target.PRNumber = p.PRNumber
		return &request{text: req}, nil
	}
	req.HeadRepoID, req.HeadBranch = headRepo, a.HeadBranch
	return &request{open: req}, nil
}

// sourceBranch is the branch in Combine that has the approved commit: the one that
// is pushed, or the item's own when its commit starts the default branch.
func sourceBranch(item *domain.WorkItem, a domain.PublicationApproval) string {
	if a.CreateDefaultBranch {
		if b := workflow.HandedInBranch(item); b != "" {
			return b
		}
	}
	return a.HeadBranch
}

// UpdateText changes the title and body of the open pull request of an item, as
// actor. It needs what an approval needs. A lost answer is an error: trying again
// sends the same request with the same key.
func (s *Service) UpdateText(ctx context.Context, actor workflow.ActionActor, workItemID, title, body string) error {
	if title == "" {
		return provisioning.Errorf(codeInvalid, "a change of the text needs a title")
	}
	item, err := s.store.GetWorkItem(ctx, workItemID)
	if err != nil {
		return err
	}
	if err := s.verify(ctx, actor, item); err != nil {
		return err
	}
	p, version, err := s.store.GetItemPublication(ctx, item.ID)
	if err != nil {
		return err
	}
	if p.State != domain.PublicationStatePROpen || p.PRNumber == nil || p.Approval == nil {
		return fmt.Errorf("%w: the item has no open pull request", domain.ErrInvalidState)
	}
	policy, err := s.store.GetPublicationPolicy(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	if t := policy.TargetOrEmpty(); p.Provider != t.Provider || p.UpstreamRepoID != t.UpstreamRepoID {
		return provisioning.Errorf(codeStale, "the pull request of this item is in another repository")
	}
	a := p.Approval
	a.PRTitle, a.PRBody, a.ContentSHA256, a.PolicyRevision = title, body, ContentSHA256(title, body), policy.Revision
	a.ApprovedByIssuer, a.ApprovedBySubject, a.ApprovedByKind = actor.Issuer, actor.Subject, actor.Kind()
	// The version tells a retry from going back to an earlier text.
	a.ApprovedAt = time.Time{}
	action, err := actionID(p, fmt.Sprintf("%s@%d", domain.PublicationText, version))
	if err != nil {
		return err
	}
	req, err := s.newRequest(ctx, p, item, domain.PublicationText, action)
	if err != nil {
		return err
	}
	if err := s.checkApprover(ctx, item.InstanceID, a); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	op, err := s.actions.UpdateUpstreamPullRequest(ctx, req.text)
	if err != nil {
		return err
	}
	if op.State != domain.ForgeOperationSucceeded {
		if op.Refusal != nil {
			return op.Refusal
		}
		return fmt.Errorf("%w: combine reports %s", domain.ErrOutcomeUnknown, commonv1.ProvisioningStepState(op.State))
	}
	a.ApprovedAt = time.Now().UTC()
	return s.store.PutItemPublication(ctx, p, version)
}

// combineTarget returns the Hive team of inst and the ID of its Combine repository.
func (s *Service) combineTarget(ctx context.Context, inst *domain.WorkflowInstance) (team, repoID string, err error) {
	name := workflow.CombineRepo(inst)
	if s.actions == nil || name == "" {
		return "", "", fmt.Errorf("%w: the instance has no Combine repository", domain.ErrActionsUnsupported)
	}
	if team, err = workflow.HiveTeamID(ctx, s.teams, inst.TeamID); err != nil {
		return "", "", err
	}
	repo, err := s.actions.Repo(ctx, name)
	if err != nil {
		return "", "", fmt.Errorf("read the Combine repository: %w", err)
	}
	return team, repo.ID, nil
}

// run starts an operation of p, or finds out what became of it.
func (s *Service) run(ctx context.Context, p *domain.WorkItemPublication, kind string) (*domain.WorkItemPublication, error) {
	action, err := actionID(p, kind)
	if err != nil {
		return nil, err
	}
	op, err := s.store.GetPublicationOperation(ctx, action)
	if errors.Is(err, domain.ErrNotFound) {
		return s.start(ctx, p, kind, action)
	}
	if err != nil {
		return nil, err
	}
	return s.reconcile(ctx, op)
}

func (s *Service) start(ctx context.Context, p *domain.WorkItemPublication, kind, action string) (*domain.WorkItemPublication, error) {
	item, err := s.store.GetWorkItem(ctx, p.WorkItemID)
	if err != nil {
		return nil, err
	}
	op := domain.PublicationOperation{ActionID: action, WorkItemID: item.ID, InstanceID: item.InstanceID, Kind: kind}
	req, err := s.newRequest(ctx, p, item, kind, action)
	if err == nil {
		err = s.checkApprover(ctx, item.InstanceID, p.Approval)
	}
	if err == nil {
		var body []byte
		if body, err = req.encode(); err != nil {
			return nil, err
		}
		op.Request = string(body)
		stored, created, berr := s.store.BeginPublicationOperation(ctx, op, checkPolicies(p.Approval, kind))
		if berr == nil && !created {
			return p, nil // somebody else does it right now
		}
		if berr == nil {
			return s.send(ctx, stored)
		}
		err = berr
	}
	if errors.Is(err, domain.ErrLeadUnknown) || provisioning.CodeOf(err) == 0 && !errors.Is(err, domain.ErrActionsUnsupported) {
		return nil, err // nothing was sent: it can be tried again
	}
	op.State, op.Detail = domain.PublicationFailed, safeDetail(err)
	return s.settle(ctx, &op, nil)
}

// send sends the stored request. The policies were checked just before.
func (s *Service) send(ctx context.Context, op *domain.PublicationOperation) (*domain.WorkItemPublication, error) {
	// A caller that hangs up must not leave an operation without its record.
	ctx = context.WithoutCancel(ctx)
	req, err := storedRequest(op)
	if err != nil {
		return nil, err
	}
	if req.push != nil {
		forge, err := s.actions.PublishForkBranch(ctx, req.push)
		if err != nil {
			return s.outcome(ctx, op, domain.ForgeOperation{}, nil, err)
		}
		return s.outcome(ctx, op, *forge, nil, nil)
	}
	res, err := s.actions.CreateUpstreamPullRequest(ctx, req.open)
	if err != nil {
		return s.outcome(ctx, op, domain.ForgeOperation{}, nil, err)
	}
	return s.outcome(ctx, op, res.Operation, res.PullRequest, nil)
}

// outcome records what an answer says about op.
func (s *Service) outcome(ctx context.Context, op *domain.PublicationOperation, forge domain.ForgeOperation, pr *domain.UpstreamPullRequestRef, err error) (*domain.WorkItemPublication, error) {
	if forge.OperationID != "" {
		op.OperationID = forge.OperationID
	}
	code := provisioning.CodeOf(err)
	switch {
	case errors.Is(err, domain.ErrOutcomeUnknown), code == codeUnknown, code == codeInProgress:
		var e *provisioning.Error
		if errors.As(err, &e) && e.OperationID != "" {
			op.OperationID = e.OperationID
		}
		op.State, op.Detail = domain.PublicationUnknown, detailUnknownOut
	case err != nil:
		op.State, op.Detail = domain.PublicationFailed, safeDetail(err)
	default:
		switch forge.State {
		case domain.ForgeOperationSucceeded:
			op.State, op.Detail = domain.PublicationSucceeded, ""
			if op.Kind == domain.PublicationPullRequest && (pr == nil || pr.PRNumber <= 0) {
				op.State, op.Detail = domain.PublicationUnknown, detailUnknownOut
			}
		case domain.ForgeOperationFailedRetryable, domain.ForgeOperationFailedPermanent, domain.ForgeOperationCancelled, domain.ForgeOperationWaitingForUser:
			op.State, op.Detail = domain.PublicationFailed, "Combine could not do it."
			if forge.Refusal != nil {
				op.Detail = safeDetail(forge.Refusal)
			}
		default:
			op.State, op.Detail = domain.PublicationUnknown, detailUnknownOut
		}
	}
	return s.settle(ctx, op, pr)
}

// safeDetail is the text of err that everybody who reads the item may see.
func safeDetail(err error) string {
	var e *provisioning.Error
	switch {
	case errors.As(err, &e):
		return e.Message
	case errors.Is(err, domain.ErrActionsUnsupported):
		return "Combine can't publish for a work item. Update it first."
	}
	return "Combine refused the call."
}

// settle stores op's state on the item, then on the operation: after a crash in
// between, the operation is asked for again.
func (s *Service) settle(ctx context.Context, op *domain.PublicationOperation, pr *domain.UpstreamPullRequestRef) (*domain.WorkItemPublication, error) {
	var p *domain.WorkItemPublication
	for try := 0; ; try++ {
		cur, version, err := s.store.GetItemPublication(ctx, op.WorkItemID)
		if err != nil {
			return nil, err
		}
		p = cur
		apply(p, op, pr)
		if err = s.store.PutItemPublication(ctx, p, version); err == nil {
			break
		}
		if !errors.Is(err, domain.ErrStaleWrite) || try == 4 {
			return nil, err
		}
	}
	return p, s.store.UpdatePublicationOperation(ctx, *op)
}

func apply(p *domain.WorkItemPublication, op *domain.PublicationOperation, pr *domain.UpstreamPullRequestRef) {
	done := p.State == domain.PublicationStateMerged || p.State == domain.PublicationStateClosed
	set := func(st domain.PublicationState, detail string) {
		if !done { // an event was faster
			p.State, p.Detail = st, detail
		}
	}
	switch {
	case op.State == domain.PublicationUnknown:
		set(domain.PublicationStateUnknownOutcome, op.Detail)
	case op.Kind == domain.PublicationPush && op.State == domain.PublicationSucceeded:
		p.PublishedSHA = p.ApprovalOrEmpty().HeadSHA
		switch {
		case p.ApprovalOrEmpty().CreateDefaultBranch:
			set(domain.PublicationStateApproved, detailFirstPush)
		case p.PRNumber != nil:
			set(domain.PublicationStatePROpen, "")
		default:
			set(domain.PublicationStateBranchPublishedPRNotOpened, detailNotOpened)
		}
	case op.Kind == domain.PublicationPush:
		// The approval is used up: the change has to be looked at again.
		p.Approval = nil
		set(domain.PublicationStateWaitingForApproval, "Nothing was published: "+op.Detail)
	case op.State == domain.PublicationSucceeded:
		number := pr.PRNumber
		p.PRNumber, p.PRURL = &number, pr.URL
		set(domain.PublicationStatePROpen, "")
	default:
		set(domain.PublicationStateBranchPublishedPRNotOpened, detailNotOpened+" "+op.Detail)
	}
}

// reconcile finds out what became of op. It asks for the operation if its ID is
// known. Otherwise it sends the same request with the same key, but only while
// the policies and the check still allow it and an agent that approved is still a
// Lead.
func (s *Service) reconcile(ctx context.Context, op *domain.PublicationOperation) (*domain.WorkItemPublication, error) {
	p, _, err := s.store.GetItemPublication(ctx, op.WorkItemID)
	if err != nil || op.State == domain.PublicationSucceeded || op.State == domain.PublicationFailed {
		return p, err
	}
	if s.actions == nil {
		return p, nil
	}
	if op.OperationID != "" {
		req, err := storedRequest(op)
		if err != nil {
			return nil, err
		}
		res, err := s.actions.Operation(ctx, req.context(), op.OperationID)
		if err != nil {
			return p, nil // still not known
		}
		return s.outcome(ctx, op, res.Operation, res.PullRequest, nil)
	}
	policy, err := s.store.GetPublicationPolicy(ctx, op.InstanceID)
	if err != nil {
		return nil, err
	}
	merge, err := s.store.GetMergePolicy(ctx, op.InstanceID)
	if err != nil {
		return nil, err
	}
	if checkPolicies(p.Approval, op.Kind)(policy, merge) != nil {
		return p, nil
	}
	if err := s.checkApprover(ctx, op.InstanceID, p.Approval); errors.Is(err, domain.ErrNotProjectLead) {
		return p, nil
	} else if err != nil {
		return nil, err
	}
	if err := s.checkItem(ctx, p); err != nil {
		return nil, err
	}
	return s.send(ctx, op)
}

// Revoke ends the consent of an instance. It is stored with the grant the policy
// has now, and Run repeats it until Combine confirms.
func (s *Service) Revoke(ctx context.Context, instanceID, key string, actor workflow.ActionActor) (*domain.PublicationPolicy, error) {
	sum := sha256.Sum256([]byte("revoke\x00" + instanceID + "\x00" + key))
	p, err := s.store.RevokePublicationConsent(ctx, domain.PublicationRevocation{
		InstanceID: instanceID, IdempotencyKey: key, CombineKey: "rev_" + hex.EncodeToString(sum[:16]),
		ActorIssuer: actor.Issuer, ActorSubject: actor.Subject, AcceptedAt: time.Now().UTC().Truncate(time.Millisecond),
	})
	if err != nil {
		return nil, err
	}
	select {
	case s.kick <- struct{}{}:
	default:
	}
	return p, nil
}

// Run repeats pending revocations and asks for open outcomes until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.RunOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

// RunOnce does one round of Run.
func (s *Service) RunOnce(ctx context.Context) {
	if s.actions == nil {
		return
	}
	pending, err := s.store.ListPendingRevocations(ctx)
	if err != nil {
		log.Error("read pending revocations", "err", err)
	}
	for _, r := range pending {
		if err := s.revoke(ctx, r); err != nil {
			log.Warn("revocation of a publication consent is still pending", "instance", r.InstanceID, "grant", r.GrantID, "err", err)
		}
	}
	ops, err := s.store.ListUnsettledPublicationOperations(ctx)
	if err != nil {
		log.Error("read unsettled publications", "err", err)
	}
	for _, op := range ops {
		if time.Since(op.UpdatedAt) < minReconcileAge && op.State == domain.PublicationStarted {
			continue // it may still run
		}
		_, err := s.reconcile(ctx, &op)
		if err == nil && op.Kind == domain.PublicationPush && op.State == domain.PublicationSucceeded {
			_, err = s.Publish(ctx, op.WorkItemID) // the pull request is left
		}
		if err != nil {
			log.Warn("the outcome of a publication is still open", "work_item", op.WorkItemID, "err", err)
		}
	}
}

// minReconcileAge is longer than a call to Combine takes.
const minReconcileAge = 2 * time.Minute

// revoke sends r once, always for the grant and with the key stored in it.
func (s *Service) revoke(ctx context.Context, r domain.PublicationRevocation) error {
	if r.TeamID == "" || r.RepoID == "" {
		inst, err := s.store.GetInstance(ctx, r.InstanceID)
		if err != nil {
			return err
		}
		if r.TeamID, r.RepoID, err = s.combineTarget(ctx, inst); err != nil {
			return err
		}
		if err := s.store.SetRevocationTarget(ctx, r); err != nil {
			return err
		}
	}
	st, err := s.actions.RevokePublication(ctx, &domain.RevokePublicationRequest{
		ActorIssuer: r.ActorIssuer, ActorSubject: r.ActorSubject, TeamID: r.TeamID, InstanceID: r.InstanceID,
		IdempotencyKey: r.CombineKey, RepoID: r.RepoID, ForgeGrantID: r.GrantID,
	})
	if err != nil {
		return err
	}
	if st != domain.ForgeOperationSucceeded {
		return fmt.Errorf("combine reports %s", commonv1.ProvisioningStepState(st))
	}
	return s.store.ConfirmRevocation(ctx, r, time.Now().UTC().Truncate(time.Millisecond))
}
