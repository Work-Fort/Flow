// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"google.golang.org/protobuf/proto"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

// ActionActor is the authenticated caller who takes a step now, as other services
// know them. Internal callers (rules, background jobs) have none.
type ActionActor struct {
	// Issuer and Subject are iss and sub of a person's token, or
	// flowauth.AgentIssuer and the Hive agent ID.
	Issuer  string
	Subject string
	// Person is set only for a person who is signed in directly.
	Person bool
	// Check, if set, says why the caller can't act in an instance through
	// another service: Flow doesn't know who they are, or a restriction of
	// their credential would be lost.
	Check func(ctx context.Context, inst *domain.WorkflowInstance) error
}

// CheckPrincipal checks that kind, issuer and subject name a person or an agent
// as WorkflowActionContext wants it.
func CheckPrincipal(kind commonv1.ActingPrincipalKind, issuer, subject string) error {
	ok := false
	switch kind {
	case commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN:
		ok = issuer != "" && issuer != flowauth.AgentIssuer
	case commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT:
		ok = issuer == flowauth.AgentIssuer
	}
	if !ok || subject == "" {
		return fmt.Errorf("%w: other services only know people by their sign-in and agents by their Hive agent ID", domain.ErrMissingRight)
	}
	return nil
}

// Verify checks that a may act in inst through another service. Call it before
// every such action.
func (a *ActionActor) Verify(ctx context.Context, inst *domain.WorkflowInstance) error {
	if a.Check != nil {
		if err := a.Check(ctx, inst); err != nil {
			return err
		}
	}
	return CheckPrincipal(a.Kind(), a.Issuer, a.Subject)
}

// Kind is what a is for other services.
func (a *ActionActor) Kind() commonv1.ActingPrincipalKind {
	if a.Person {
		return commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_HUMAN
	}
	return commonv1.ActingPrincipalKind_ACTING_PRINCIPAL_KIND_AGENT
}

// WithWorkflowActions sets Combine's calls for merges as the one who acts.
// Returns s for chaining.
func (s *Service) WithWorkflowActions(a domain.WorkflowActions) *Service {
	s.actions = a
	return s
}

// checkMergePolicy applies the merge policy of an instance to actor, and checks
// that actor can merge through Combine. It is only ever a ceiling: the usual
// rights are checked elsewhere. An agent has to be a Lead of the project now. It
// returns nil, nil without a policy.
func (s *Service) checkMergePolicy(ctx context.Context, inst *domain.WorkflowInstance, actor *ActionActor) (*flowv1.InstanceMergePolicy, error) {
	p, err := s.store.GetMergePolicy(ctx, inst.ID)
	if err != nil || p == nil {
		return nil, err
	}
	switch p.GetMergePolicy() {
	case commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES:
		if actor != nil { // mergeAsActor refuses nobody
			if err := actor.Verify(ctx, inst); err != nil {
				return nil, err
			}
			if !actor.Person {
				if err := CheckProjectLead(ctx, s.store, s.teamDirectory, inst, actor.Subject); err != nil {
					return nil, err
				}
			}
		}
		return p, nil
	case commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY:
		if actor != nil && actor.Person && actor.Verify(ctx, inst) == nil {
			return p, nil
		}
		return nil, fmt.Errorf("%w: only a person who is signed in directly may merge here", domain.ErrMergePolicyDenied)
	case commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY:
		return nil, fmt.Errorf("%w: the upstream maintainers decide", domain.ErrMergePolicyDenied)
	}
	return nil, fmt.Errorf("%w: the merge policy is not known, so nobody may merge", domain.ErrMergePolicyDenied)
}

// checkBranchPush applies the merge policy to a push to branch of the upstream.
// Pushing the main branch is a merge, and with UPSTREAM_ONLY no branch of the
// upstream may be written.
func (s *Service) checkBranchPush(ctx context.Context, inst *domain.WorkflowInstance, item *domain.WorkItem, branch string, actor *ActionActor) error {
	p, err := s.store.GetMergePolicy(ctx, inst.ID)
	if err != nil || p == nil {
		return err
	}
	branch = strings.TrimPrefix(strings.TrimSpace(branch), "refs/heads/")
	trunk := false
	for _, b := range []string{"main", "master", instanceConfig(inst, "github").DefaultBase, instanceConfig(inst, "combine").DefaultBase, stringField(item.Fields, "base_branch")} {
		trunk = trunk || b != "" && b == branch
	}
	if !trunk && (p.GetMergePolicy() == commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES || p.GetMergePolicy() == commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY) {
		return nil
	}
	_, err = s.checkMergePolicy(ctx, inst, actor)
	return err
}

// actorMerge is a merge in an instance with a merge policy.
type actorMerge struct {
	inst        *domain.WorkflowInstance
	itemID      string
	actor       *ActionActor
	adapter     string // of the pull request: "combine" or "github"
	combineRepo string
	number      int64
	base        string
	head        string
	method      string
	title       string
}

// mergeAsActor merges through Combine for whoever acts now. Combine checks its
// own policy for the repository, the actor's rights and the exact head once more.
// Flow's own rights are never used in their place, so a merge without a known
// actor is refused. A retry has the same key, so a merge whose answer was lost
// isn't done twice. A refusal is final: it never merges as somebody else instead.
func (s *Service) mergeAsActor(ctx context.Context, m actorMerge) (*domain.MergePullRequestResult, error) {
	if m.actor == nil {
		return nil, fmt.Errorf("%w: Combine has to know who merges, and nobody is signed in", domain.ErrMergePolicyDenied)
	}
	if err := m.actor.Verify(ctx, m.inst); err != nil {
		return nil, err
	}
	if s.actions == nil {
		return nil, fmt.Errorf("%w: no Combine adapter is configured", domain.ErrActionsUnsupported)
	}
	if m.combineRepo == "" {
		return nil, fmt.Errorf("%w: the instance has no Combine repository", domain.ErrInvalidState)
	}
	repo, err := s.actions.Repo(ctx, m.combineRepo)
	if err != nil {
		return nil, fmt.Errorf("read the Combine repository: %w", err)
	}
	team, err := HiveTeamID(ctx, s.teamDirectory, m.inst.TeamID)
	if err != nil {
		return nil, err
	}
	req := &combinev1.WorkflowMergeRequest{RepoId: repo.GetId(), MergeMethod: m.method, CommitTitle: m.title}
	target := &commonv1.WorkflowActionTarget{Provider: "combine", RepoId: repo.GetId(), PrNumber: proto.Int64(m.number), BaseRef: m.base, ExpectedHeadSha: m.head}
	if m.adapter != "combine" {
		pub, err := s.store.GetPublicationPolicy(ctx, m.inst.ID)
		if err != nil {
			return nil, err
		}
		if pub.GetTarget() == nil || pub.GetPublishGrantId() == "" || pub.GetConsentRevokedAt() != nil {
			return nil, provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING, "a merge on the upstream forge needs a grant in the publication policy")
		}
		target.Provider, target.RepoId = pub.GetTarget().GetProvider(), pub.GetTarget().GetUpstreamRepoId()
		req.ForgeGrantId, req.ExpectedGrantRevision = pub.GetPublishGrantId(), pub.GetPublishGrantRevision()
	}
	req.Context = &commonv1.WorkflowActionContext{
		ActorIssuer: m.actor.Issuer, ActorSubject: m.actor.Subject, ActorKind: m.actor.Kind(),
		TeamId: team, InstanceId: m.inst.ID, WorkItemId: m.itemID, Target: target,
		// The revision of Combine's policy for the repository, not of Flow's.
		PolicyRevision: repo.GetMergePolicyRevision(),
	}
	fp, err := provisioning.Fingerprint(req)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte("merge\x00" + fp))
	req.Context.ActionId = "act_" + hex.EncodeToString(sum[:16])
	req.IdempotencyKey = req.Context.ActionId

	// The policy was read a while ago: since then the forge was asked for the pull
	// request and its checks.
	if _, err := s.checkMergePolicy(ctx, m.inst, m.actor); err != nil {
		return nil, err
	}
	res, err := s.actions.Merge(ctx, req)
	switch provisioning.CodeOf(err) {
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED:
		return nil, fmt.Errorf("%w: %w", domain.ErrPullRequestChanged, err)
	case commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED:
		return nil, fmt.Errorf("%w: %w", domain.ErrMergePolicyDenied, err)
	}
	if err != nil {
		return nil, err
	}
	if st := res.GetOperation().GetState(); st != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED && !res.GetAlreadyMerged() {
		if e := provisioning.FromProto(res.GetOperation().GetError()); e != nil {
			return nil, e
		}
		return nil, fmt.Errorf("%w: combine reports %s", domain.ErrOutcomeUnknown, st)
	}
	return &domain.MergePullRequestResult{SHA: res.GetMergeSha(), Merged: true, AlreadyMerged: res.GetAlreadyMerged()}, nil
}

// HiveTeamID returns the Hive ID of an instance's team, which may be stored as an
// ID or a slug. Without a directory it is taken as an ID.
func HiveTeamID(ctx context.Context, dir domain.TeamDirectory, team string) (string, error) {
	if team == "" {
		return "", errors.New("the instance has no team")
	}
	if dir == nil {
		return team, nil
	}
	teams, err := dir.ListTeams(ctx)
	if err != nil {
		return "", fmt.Errorf("read the team directory: %w", err)
	}
	bySlug := ""
	for _, t := range teams {
		if t.ID == team {
			return t.ID, nil
		}
		if t.Slug == team {
			bySlug = t.ID
		}
	}
	if bySlug == "" {
		return "", fmt.Errorf("%w: Hive doesn't know the team of the instance", domain.ErrRuntimeUnavailable)
	}
	return bySlug, nil
}

// CombineRepo is the name of the Combine repository of an instance, or empty.
func CombineRepo(inst *domain.WorkflowInstance) string {
	return strings.TrimSpace(instanceConfig(inst, "combine").Repo)
}
