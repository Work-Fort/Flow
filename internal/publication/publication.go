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
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	leadReviewed = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED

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
}

// New returns a Service. Without actions nothing can be published and
// revocations stay pending. teams may be nil.
func New(store domain.Store, actions domain.WorkflowActions, teams domain.TeamDirectory) *Service {
	return &Service{store: store, actions: actions, teams: teams, kick: make(chan struct{}, 1)}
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
func checkPolicies(a *flowv1.PublicationApproval, kind string) domain.PublicationPolicyCheck {
	return func(p *flowv1.PublicationPolicy, m *flowv1.InstanceMergePolicy) error {
		if p.GetConsentRevokedAt() != nil {
			return provisioning.Errorf(codeConsent, "the consent to publish was revoked")
		}
		t := p.GetTarget()
		if t == nil || p.GetPublishGrantId() == "" {
			return provisioning.Errorf(codeConsent, "publishing is off for this instance")
		}
		if p.GetRevision() != a.GetPolicyRevision() {
			return provisioning.Errorf(codeStale, "the publication policy changed since the approval; approve the change again")
		}
		person := a.GetApprovedByKind() == commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN
		if !person && p.GetApprovalMode() != leadReviewed {
			return provisioning.Errorf(codeConsent, "a person has to approve each change")
		}
		if a.GetBaseRef() != t.GetUpstreamBaseRef() {
			return provisioning.Errorf(codeStale, "the target changed since the approval")
		}
		mp := m.GetMergePolicy()
		if t.GetForkRepoId() != "" && (!t.GetForkVerified() || mp != commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY) {
			return provisioning.Errorf(codeMergeDenied, "publishing to a fork needs a verified fork and MERGE_POLICY_UPSTREAM_ONLY")
		}
		if t.GetForkRepoId() == "" && mp == commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY {
			return provisioning.Errorf(codeMergeDenied, "no branch of the upstream may be written")
		}
		if kind != domain.PublicationPush {
			return nil
		}
		if !a.GetCreateDefaultBranch() {
			if a.GetHeadBranch() == t.GetUpstreamBaseRef() {
				return provisioning.Errorf(codeMergeDenied, "the default branch is never pushed")
			}
			return nil
		}
		switch {
		case t.GetForkRepoId() != "":
			return provisioning.Errorf(codeMergeDenied, "the default branch of a fork is never created")
		case a.GetHeadBranch() != t.GetUpstreamBaseRef():
			return provisioning.Errorf(codeInvalid, "only the default branch can be created this way")
		case mp == commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES, mp == commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY && person:
			return nil
		}
		return provisioning.Errorf(codeMergeDenied, "the merge policy doesn't allow a push to the default branch")
	}
}

// Approve records that actor, who reviewed exactly change, approves it. The
// caller checked that they may approve. An agent needs the standing consent and
// is the actor itself. Nothing leaves the fort yet.
func (s *Service) Approve(ctx context.Context, actor workflow.ActionActor, c Change) (*flowv1.WorkItemPublication, error) {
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
	a := &flowv1.PublicationApproval{
		HeadSha: c.HeadSHA, HeadBranch: c.HeadBranch, BaseRef: policy.GetTarget().GetUpstreamBaseRef(), PolicyRevision: policy.GetRevision(),
		PrTitle: c.Title, PrBody: c.Body, ContentSha256: ContentSHA256(c.Title, c.Body),
		ApprovedByIssuer: actor.Issuer, ApprovedBySubject: actor.Subject, ApprovedByKind: actor.Kind(), ApprovedAt: timestamppb.Now(),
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
		p = &flowv1.WorkItemPublication{WorkItemId: item.ID}
	} else if err != nil {
		return nil, err
	}
	target := policy.GetTarget()
	switch {
	case p.State == flowv1.PublicationState_PUBLICATION_STATE_MERGED, p.State == flowv1.PublicationState_PUBLICATION_STATE_CLOSED:
		return nil, fmt.Errorf("%w: the pull request of this item is not open any more", domain.ErrInvalidState)
	case p.PrNumber != nil && (p.Provider != target.GetProvider() || p.UpstreamRepoId != target.GetUpstreamRepoId()):
		return nil, provisioning.Errorf(codeStale, "the pull request of this item is in another repository")
	}
	if p.PublishedSha != a.HeadSha || p.Approval.GetHeadBranch() != a.HeadBranch {
		p.PublishedSha = ""
	}
	p.Approval, p.State, p.Detail = a, flowv1.PublicationState_PUBLICATION_STATE_APPROVED, ""
	p.Provider, p.UpstreamRepoId = target.GetProvider(), target.GetUpstreamRepoId()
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
func (s *Service) checkApprover(ctx context.Context, instanceID string, a *flowv1.PublicationApproval) error {
	if a.GetApprovedByKind() == commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN {
		return nil
	}
	inst, err := s.store.GetInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	return workflow.CheckProjectLead(ctx, s.store, s.teams, inst, a.GetApprovedBySubject())
}

// Publish does what is left for the approved change: the push, then the pull
// request. They are separate operations, and the policies are checked before
// each. The answer shows how far it got; an error means it is not even known
// that.
func (s *Service) Publish(ctx context.Context, workItemID string) (*flowv1.WorkItemPublication, error) {
	p, _, err := s.store.GetItemPublication(ctx, workItemID)
	if err != nil {
		return nil, err
	}
	if p.GetApproval() == nil || p.State == flowv1.PublicationState_PUBLICATION_STATE_MERGED || p.State == flowv1.PublicationState_PUBLICATION_STATE_CLOSED {
		return p, nil
	}
	if p.GetPublishedSha() != p.GetApproval().GetHeadSha() {
		if p, err = s.run(ctx, p, domain.PublicationPush); err != nil {
			return nil, err
		}
	}
	if p.GetPublishedSha() == "" || p.GetPublishedSha() != p.GetApproval().GetHeadSha() || p.PrNumber != nil || p.GetApproval().GetCreateDefaultBranch() {
		return p, nil
	}
	return s.run(ctx, p, domain.PublicationPullRequest)
}

// actionID names one operation of one approval, the same for every try.
func actionID(p *flowv1.WorkItemPublication, kind string) (string, error) {
	fp, err := provisioning.Fingerprint(p.GetApproval())
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(kind + "\x00" + p.GetWorkItemId() + "\x00" + fp))
	return "act_" + hex.EncodeToString(sum[:16]), nil
}

// request builds the exact request of an operation.
func (s *Service) request(ctx context.Context, p *flowv1.WorkItemPublication, item *domain.WorkItem, kind, action string) (proto.Message, error) {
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
	a, t := p.GetApproval(), policy.GetTarget()
	if err := checkPolicies(a, kind)(policy, merge); err != nil {
		return nil, err
	}
	// Older versions approved for agents with the issuer of a token.
	if workflow.CheckPrincipal(a.GetApprovedByKind(), a.GetApprovedByIssuer(), a.GetApprovedBySubject()) != nil {
		return nil, provisioning.Errorf(codeInvalid, "the approval doesn't say who gave it in a way that Combine accepts; approve the change again")
	}
	team, repo, err := s.combineTarget(ctx, inst)
	if err != nil {
		return nil, err
	}
	wctx := &commonv1.WorkflowActionContext{
		ActorIssuer: a.GetApprovedByIssuer(), ActorSubject: a.GetApprovedBySubject(), ActorKind: a.GetApprovedByKind(),
		TeamId: team, InstanceId: instanceID, WorkItemId: p.GetWorkItemId(), ActionId: action, PolicyRevision: a.GetPolicyRevision(),
	}
	headRepo := t.GetForkRepoId()
	if headRepo == "" {
		headRepo = t.GetUpstreamRepoId()
	}
	if kind == domain.PublicationPush {
		wctx.Target = &commonv1.WorkflowActionTarget{Provider: t.GetProvider(), RepoId: headRepo, BaseRef: a.GetHeadBranch(), ExpectedHeadSha: a.GetHeadSha()}
		return &combinev1.PublishForkBranchRequest{Context: wctx, IdempotencyKey: action, RepoId: repo, SourceBranch: sourceBranch(item, a),
			PublishGrantId: policy.GetPublishGrantId(), ExpectedGrantRevision: policy.GetPublishGrantRevision(), CreateDefaultBranch: a.GetCreateDefaultBranch()}, nil
	}
	wctx.Target = &commonv1.WorkflowActionTarget{Provider: t.GetProvider(), RepoId: t.GetUpstreamRepoId(), BaseRef: a.GetBaseRef(), ExpectedHeadSha: a.GetHeadSha()}
	if kind == domain.PublicationText {
		wctx.Target.PrNumber = p.PrNumber
		return &combinev1.UpdateUpstreamPullRequestRequest{Context: wctx, IdempotencyKey: action, RepoId: repo,
			PublishGrantId: policy.GetPublishGrantId(), ExpectedGrantRevision: policy.GetPublishGrantRevision(),
			Content: &combinev1.UpstreamPullRequestContent{Title: a.GetPrTitle(), Body: a.GetPrBody(), ContentSha256: a.GetContentSha256()}}, nil
	}
	return &combinev1.CreateUpstreamPullRequestRequest{Context: wctx, IdempotencyKey: action, RepoId: repo, HeadRepoId: headRepo, HeadBranch: a.GetHeadBranch(),
		PublishGrantId: policy.GetPublishGrantId(), ExpectedGrantRevision: policy.GetPublishGrantRevision(),
		Content: &combinev1.UpstreamPullRequestContent{Title: a.GetPrTitle(), Body: a.GetPrBody(), ContentSha256: a.GetContentSha256()}}, nil
}

// sourceBranch is the branch in Combine that has the approved commit: the one that
// is pushed, or the item's own when its commit starts the default branch.
func sourceBranch(item *domain.WorkItem, a *flowv1.PublicationApproval) string {
	if a.GetCreateDefaultBranch() {
		if b := workflow.HandedInBranch(item); b != "" {
			return b
		}
	}
	return a.GetHeadBranch()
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
	if p.GetState() != flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN || p.PrNumber == nil || p.GetApproval() == nil {
		return fmt.Errorf("%w: the item has no open pull request", domain.ErrInvalidState)
	}
	policy, err := s.store.GetPublicationPolicy(ctx, item.InstanceID)
	if err != nil {
		return err
	}
	if t := policy.GetTarget(); p.GetProvider() != t.GetProvider() || p.GetUpstreamRepoId() != t.GetUpstreamRepoId() {
		return provisioning.Errorf(codeStale, "the pull request of this item is in another repository")
	}
	a := p.GetApproval()
	a.PrTitle, a.PrBody, a.ContentSha256, a.PolicyRevision = title, body, ContentSHA256(title, body), policy.GetRevision()
	a.ApprovedByIssuer, a.ApprovedBySubject, a.ApprovedByKind = actor.Issuer, actor.Subject, actor.Kind()
	// The version tells a retry from going back to an earlier text.
	a.ApprovedAt = nil
	action, err := actionID(p, fmt.Sprintf("%s@%d", domain.PublicationText, version))
	if err != nil {
		return err
	}
	req, err := s.request(ctx, p, item, domain.PublicationText, action)
	if err != nil {
		return err
	}
	if err := s.checkApprover(ctx, item.InstanceID, a); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	res, err := s.actions.UpdateUpstreamPullRequest(ctx, req.(*combinev1.UpdateUpstreamPullRequestRequest))
	if err != nil {
		return err
	}
	if st := res.GetOperation().GetState(); st != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED {
		if e := provisioning.FromProto(res.GetOperation().GetError()); e != nil {
			return e
		}
		return fmt.Errorf("%w: combine reports %s", domain.ErrOutcomeUnknown, st)
	}
	a.ApprovedAt = timestamppb.Now()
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
	return team, repo.GetId(), nil
}

// run starts an operation of p, or finds out what became of it.
func (s *Service) run(ctx context.Context, p *flowv1.WorkItemPublication, kind string) (*flowv1.WorkItemPublication, error) {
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

func (s *Service) start(ctx context.Context, p *flowv1.WorkItemPublication, kind, action string) (*flowv1.WorkItemPublication, error) {
	item, err := s.store.GetWorkItem(ctx, p.GetWorkItemId())
	if err != nil {
		return nil, err
	}
	op := domain.PublicationOperation{ActionID: action, WorkItemID: item.ID, InstanceID: item.InstanceID, Kind: kind}
	req, err := s.request(ctx, p, item, kind, action)
	if err == nil {
		err = s.checkApprover(ctx, item.InstanceID, p.GetApproval())
	}
	if err == nil {
		var body []byte
		if body, err = wire.Marshal(req); err != nil {
			return nil, err
		}
		op.Request = string(body)
		stored, created, berr := s.store.BeginPublicationOperation(ctx, op, checkPolicies(p.GetApproval(), kind))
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
func (s *Service) send(ctx context.Context, op *domain.PublicationOperation) (*flowv1.WorkItemPublication, error) {
	// A caller that hangs up must not leave an operation without its record.
	ctx = context.WithoutCancel(ctx)
	var forge *combinev1.ForgeOperation
	var pr *combinev1.UpstreamPullRequestRef
	var err error
	switch op.Kind {
	case domain.PublicationPush:
		req, resp := &combinev1.PublishForkBranchRequest{}, &combinev1.PublishForkBranchResponse{}
		if err = wire.Unmarshal([]byte(op.Request), req); err != nil {
			return nil, err
		}
		if resp, err = s.actions.PublishForkBranch(ctx, req); err == nil {
			forge = resp.GetOperation()
		}
	case domain.PublicationPullRequest:
		req, resp := &combinev1.CreateUpstreamPullRequestRequest{}, &combinev1.CreateUpstreamPullRequestResponse{}
		if err = wire.Unmarshal([]byte(op.Request), req); err != nil {
			return nil, err
		}
		if resp, err = s.actions.CreateUpstreamPullRequest(ctx, req); err == nil {
			forge, pr = resp.GetOperation(), resp.GetPullRequest()
		}
	default:
		return nil, fmt.Errorf("unknown publication operation %q", op.Kind)
	}
	return s.outcome(ctx, op, forge, pr, err)
}

// outcome records what an answer says about op.
func (s *Service) outcome(ctx context.Context, op *domain.PublicationOperation, forge *combinev1.ForgeOperation, pr *combinev1.UpstreamPullRequestRef, err error) (*flowv1.WorkItemPublication, error) {
	if forge.GetOperationId() != "" {
		op.OperationID = forge.GetOperationId()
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
		switch forge.GetState() {
		case commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED:
			op.State, op.Detail = domain.PublicationSucceeded, ""
			if op.Kind == domain.PublicationPullRequest && pr.GetPrNumber() <= 0 {
				op.State, op.Detail = domain.PublicationUnknown, detailUnknownOut
			}
		case commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_RETRYABLE, commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_FAILED_PERMANENT,
			commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_CANCELLED, commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_WAITING_FOR_USER:
			op.State, op.Detail = domain.PublicationFailed, "Combine could not do it."
			if e := provisioning.FromProto(forge.GetError()); e != nil {
				op.Detail = safeDetail(e)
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
func (s *Service) settle(ctx context.Context, op *domain.PublicationOperation, pr *combinev1.UpstreamPullRequestRef) (*flowv1.WorkItemPublication, error) {
	var p *flowv1.WorkItemPublication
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

func apply(p *flowv1.WorkItemPublication, op *domain.PublicationOperation, pr *combinev1.UpstreamPullRequestRef) {
	done := p.State == flowv1.PublicationState_PUBLICATION_STATE_MERGED || p.State == flowv1.PublicationState_PUBLICATION_STATE_CLOSED
	set := func(st flowv1.PublicationState, detail string) {
		if !done { // an event was faster
			p.State, p.Detail = st, detail
		}
	}
	switch {
	case op.State == domain.PublicationUnknown:
		set(flowv1.PublicationState_PUBLICATION_STATE_UNKNOWN_OUTCOME, op.Detail)
	case op.Kind == domain.PublicationPush && op.State == domain.PublicationSucceeded:
		p.PublishedSha = p.GetApproval().GetHeadSha()
		switch {
		case p.GetApproval().GetCreateDefaultBranch():
			set(flowv1.PublicationState_PUBLICATION_STATE_APPROVED, detailFirstPush)
		case p.PrNumber != nil:
			set(flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN, "")
		default:
			set(flowv1.PublicationState_PUBLICATION_STATE_BRANCH_PUBLISHED_PR_NOT_OPENED, detailNotOpened)
		}
	case op.Kind == domain.PublicationPush:
		// The approval is used up: the change has to be looked at again.
		p.Approval = nil
		set(flowv1.PublicationState_PUBLICATION_STATE_WAITING_FOR_APPROVAL, "Nothing was published: "+op.Detail)
	case op.State == domain.PublicationSucceeded:
		p.PrNumber, p.PrUrl = proto.Int64(pr.GetPrNumber()), pr.GetUrl()
		set(flowv1.PublicationState_PUBLICATION_STATE_PR_OPEN, "")
	default:
		set(flowv1.PublicationState_PUBLICATION_STATE_BRANCH_PUBLISHED_PR_NOT_OPENED, detailNotOpened+" "+op.Detail)
	}
}

// reconcile finds out what became of op. It asks for the operation if its ID is
// known. Otherwise it sends the same request with the same key, but only while
// the policies still allow it and an agent that approved is still a Lead.
func (s *Service) reconcile(ctx context.Context, op *domain.PublicationOperation) (*flowv1.WorkItemPublication, error) {
	p, _, err := s.store.GetItemPublication(ctx, op.WorkItemID)
	if err != nil || op.State == domain.PublicationSucceeded || op.State == domain.PublicationFailed {
		return p, err
	}
	if s.actions == nil {
		return p, nil
	}
	if op.OperationID != "" {
		var req struct {
			ctx *commonv1.WorkflowActionContext
		}
		if req.ctx, err = contextOf(op); err != nil {
			return nil, err
		}
		res, err := s.actions.Operation(ctx, &combinev1.GetForgeOperationRequest{Context: req.ctx, OperationId: op.OperationID})
		if err != nil {
			return p, nil // still not known
		}
		return s.outcome(ctx, op, res.GetOperation(), res.GetPullRequest(), nil)
	}
	policy, err := s.store.GetPublicationPolicy(ctx, op.InstanceID)
	if err != nil {
		return nil, err
	}
	merge, err := s.store.GetMergePolicy(ctx, op.InstanceID)
	if err != nil {
		return nil, err
	}
	if checkPolicies(p.GetApproval(), op.Kind)(policy, merge) != nil {
		return p, nil
	}
	if err := s.checkApprover(ctx, op.InstanceID, p.GetApproval()); errors.Is(err, domain.ErrNotProjectLead) {
		return p, nil
	} else if err != nil {
		return nil, err
	}
	return s.send(ctx, op)
}

func contextOf(op *domain.PublicationOperation) (*commonv1.WorkflowActionContext, error) {
	if op.Kind == domain.PublicationPush {
		var r combinev1.PublishForkBranchRequest
		err := wire.Unmarshal([]byte(op.Request), &r)
		return r.GetContext(), err
	}
	var r combinev1.CreateUpstreamPullRequestRequest
	err := wire.Unmarshal([]byte(op.Request), &r)
	return r.GetContext(), err
}

// Revoke ends the consent of an instance. It is stored with the grant the policy
// has now, and Run repeats it until Combine confirms.
func (s *Service) Revoke(ctx context.Context, instanceID, key string, actor workflow.ActionActor) (*flowv1.PublicationPolicy, error) {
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
	res, err := s.actions.RevokePublication(ctx, &combinev1.RevokeForgePublicationRequest{
		ActorIssuer: r.ActorIssuer, ActorSubject: r.ActorSubject, TeamId: r.TeamID, InstanceId: r.InstanceID,
		IdempotencyKey: r.CombineKey, RepoId: r.RepoID, ForgeGrantId: r.GrantID,
	})
	if err != nil {
		return err
	}
	if st := res.GetState(); st != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED {
		return fmt.Errorf("combine reports %s", st)
	}
	return s.store.ConfirmRevocation(ctx, r, time.Now().UTC().Truncate(time.Millisecond))
}
