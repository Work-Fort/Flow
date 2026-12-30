// SPDX-License-Identifier: Apache-2.0
package publication_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/publication"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const (
	sha1      = "1111111111111111111111111111111111111111"
	sha2      = "2222222222222222222222222222222222222222"
	succeeded = domain.ForgeOperationSucceeded

	notOpened = domain.PublicationStateBranchPublishedPRNotOpened
	waiting   = domain.PublicationStateWaitingForApproval
	unknown   = domain.PublicationStateUnknownOutcome
	prOpen    = domain.PublicationStatePROpen

	consentMissing = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONSENT_MISSING
	mergeDenied    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_MERGE_POLICY_DENIED
	needsConfirm   = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	headChanged    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_HEAD_CHANGED
)

var (
	lead   = workflow.ActionActor{Issuer: "urn:workfort:hive:agents", Subject: "lead-1"}
	person = workflow.ActionActor{Issuer: "https://id.example.test", Subject: "person-1", Person: true}
	change = publication.Change{WorkItemID: "wi-1", HeadSHA: sha1, HeadBranch: "wi-1-change", Title: "Fix the parser", Body: "Handles an empty list."}
)

// fakeCombine records the calls and answers what the test says.
type fakeCombine struct {
	domain.WorkflowActions
	pushes  []*domain.PublishForkBranchRequest
	prs     []*domain.UpstreamPullRequestRequest
	texts   []*domain.UpstreamPullRequestRequest
	revokes []*domain.RevokePublicationRequest
	onPush  func() error
	onPR    func() error
	onText  func() error
	revoke  func() (domain.ForgeOperationState, error)
}

func (f *fakeCombine) Repo(context.Context, string) (*domain.CombineRepoRef, error) {
	return &domain.CombineRepoRef{ID: "102"}, nil
}

func (f *fakeCombine) PublishForkBranch(_ context.Context, r *domain.PublishForkBranchRequest) (*domain.ForgeOperation, error) {
	f.pushes = append(f.pushes, r)
	if f.onPush != nil {
		if err := f.onPush(); err != nil {
			return nil, err
		}
	}
	return &domain.ForgeOperation{OperationID: "op-push", State: succeeded}, nil
}

func (f *fakeCombine) CreateUpstreamPullRequest(_ context.Context, r *domain.UpstreamPullRequestRequest) (*domain.UpstreamPullRequestResult, error) {
	f.prs = append(f.prs, r)
	if f.onPR != nil {
		if err := f.onPR(); err != nil {
			return nil, err
		}
	}
	return &domain.UpstreamPullRequestResult{Operation: domain.ForgeOperation{OperationID: "op-pr", State: succeeded},
		PullRequest: &domain.UpstreamPullRequestRef{PRNumber: 42}}, nil
}

func (f *fakeCombine) UpdateUpstreamPullRequest(_ context.Context, r *domain.UpstreamPullRequestRequest) (*domain.ForgeOperation, error) {
	f.texts = append(f.texts, r)
	if f.onText != nil {
		if err := f.onText(); err != nil {
			return nil, err
		}
	}
	return &domain.ForgeOperation{OperationID: "op-text", State: succeeded}, nil
}

func (f *fakeCombine) RevokePublication(_ context.Context, r *domain.RevokePublicationRequest) (domain.ForgeOperationState, error) {
	f.revokes = append(f.revokes, r)
	return f.revoke()
}

type env struct {
	t     *testing.T
	store domain.Store
	c     *fakeCombine
	dir   *directory
	svc   *publication.Service
}

// directory is Hive's team directory, with one project that both instances of
// the tests belong to and one next to it.
type directory struct {
	leads, sibling []string
	err            error
	asked          int
	// failAt is the read from which on err counts.
	failAt int
}

func (d *directory) ListTeams(context.Context) ([]domain.DirectoryTeam, error) {
	if d.asked++; d.err != nil && d.asked >= d.failAt {
		return nil, d.err
	}
	return []domain.DirectoryTeam{{ID: "team-a", Slug: "a", Projects: []domain.DirectoryProject{
		{ID: "prj_1", Name: "orbit", LeadAgentIDs: d.leads}, {ID: "prj_2", Name: "comet", LeadAgentIDs: d.sibling}}}}, nil
}

// newEnv has an instance with the given policies. fork selects contribution mode.
func newEnv(t *testing.T, mode domain.PublicationApprovalMode, merge domain.MergePolicy, fork bool) *env {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &env{t: t, store: store, c: &fakeCombine{}, dir: &directory{leads: []string{"lead-1"}}}
	e.svc = publication.New(store, e.c, e.dir)
	ctx := t.Context()
	e.must(store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Key: "voc", Name: "voc"}))
	e.must(store.CreateProject(ctx, &domain.Project{ID: "prj_1", Name: "orbit", ChannelName: "#orbit", VocabularyID: "voc"}))
	e.must(store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp", TemplateID: "tpl", Key: "a", Name: "A", Type: domain.StepTypeTask}}}))
	e.must(store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins-1", TemplateID: "tpl", TemplateVersion: 1, TeamID: "team-a", ProjectID: "prj_1", Name: "i",
		IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic", InstanceID: "ins-1", AdapterType: "combine", Config: json.RawMessage(`{"repo":"orbit"}`)}}}))
	e.must(store.CreateWorkItem(ctx, &domain.WorkItem{ID: "wi-1", InstanceID: "ins-1", Title: "secret internal title", CurrentStepID: "stp", Priority: domain.PriorityNormal}))
	_, err = store.SetMergePolicy(ctx, "ins-1", 0, merge)
	e.must(err)
	e.setPolicy(0, mode, "grant-1", fork)
	return e
}

func (e *env) must(err error) {
	e.t.Helper()
	if err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) setPolicy(rev int64, mode domain.PublicationApprovalMode, grant string, fork bool) {
	e.t.Helper()
	target := &domain.PublicationTarget{Provider: "github", UpstreamRepoID: "gh-900", UpstreamBaseRef: "main"}
	if fork {
		target.ForkRepoID, target.ForkVerified = "gh-901", true
	}
	_, err := e.store.SetPublicationPolicy(e.t.Context(), "ins-1", rev, &domain.PublicationPolicy{ApprovalMode: mode, Target: target, PublishGrantID: grant, PublishGrantRevision: 2})
	e.must(err)
}

func (e *env) publish(a workflow.ActionActor, c publication.Change) *domain.WorkItemPublication {
	e.t.Helper()
	_, err := e.svc.Approve(e.t.Context(), a, c)
	e.must(err)
	p, err := e.svc.Publish(e.t.Context(), "wi-1")
	e.must(err)
	return p
}

const (
	byLead   = domain.PublicationApprovalLeadReviewed
	byHuman  = domain.PublicationApprovalHumanEachChange
	upstream = domain.MergePolicyUpstreamOnly
	leads    = domain.MergePolicyLeadApproves
	humans   = domain.MergePolicyHumanOnly
)

// Vector lead-publishes-as-lead.
func TestLeadPublishesAsLead(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	p := e.publish(lead, change)
	if p.State != prOpen || p.PRNumber == nil || *p.PRNumber != 42 || p.PublishedSHA != sha1 || len(e.c.pushes) != 1 || len(e.c.prs) != 1 {
		t.Fatalf("publication = %v", p)
	}
	push, pr := e.c.pushes[0], e.c.prs[0]
	c := push.Context
	if c.ActorIssuer != "urn:workfort:hive:agents" || c.ActorSubject != "lead-1" || c.ActorKind != domain.ActingPrincipalAgent || c.TeamID != "team-a" || c.PolicyRevision != 1 ||
		c.Target.RepoID != "gh-901" || c.Target.BaseRef != "wi-1-change" || c.Target.ExpectedHeadSHA != sha1 || push.RepoID != "102" ||
		push.PublishGrantID != "grant-1" || push.ExpectedGrantRevision != 2 || push.CreateDefaultBranch {
		t.Errorf("push = %v", push)
	}
	if pr.Context.Target.RepoID != "gh-900" || pr.Context.Target.BaseRef != "main" || pr.HeadRepoID != "gh-901" || pr.IdempotencyKey == push.IdempotencyKey ||
		pr.Content.Title != change.Title || pr.Content.Body != change.Body ||
		pr.Content.ContentSHA256 != "78e5f40d62d1d9ccdb9406933c2ea83c3e96e6cef963578616f0ab06a50dcbc0" {
		t.Errorf("pull request = %v", pr)
	}
	// Again: nothing is done twice.
	_, err := e.svc.Publish(t.Context(), "wi-1")
	e.must(err)
	if len(e.c.pushes) != 1 || len(e.c.prs) != 1 {
		t.Errorf("published twice")
	}
}

// Approvals of agents that an older Flow stored have the issuer of a token.
func TestOldAgentApprovalIsNotSent(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	p, err := e.svc.Approve(t.Context(), lead, change)
	e.must(err)
	_, version, err := e.store.GetItemPublication(t.Context(), "wi-1")
	e.must(err)
	p.Approval.ApprovedByIssuer = "https://id.example.test"
	e.must(e.store.PutItemPublication(t.Context(), p, version))
	if p, err = e.svc.Publish(t.Context(), "wi-1"); err != nil || p.State != waiting || p.Approval != nil || len(e.c.pushes) != 0 {
		t.Fatalf("publication = %v, %v; pushes = %v", p, err, e.c.pushes)
	}
	if p = e.publish(lead, change); p.State != prOpen {
		t.Errorf("approved again: %v", p)
	}
}

// Vectors agent-credential-restrictions-refused and agent-identity-not-inferred,
// for publications.
func TestPublicationNeedsAVerifiedActor(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	restricted := lead
	restricted.Check = func(context.Context, *domain.WorkflowInstance) error { return domain.ErrCredentialRestricted }
	for _, tc := range []struct {
		actor workflow.ActionActor
		want  error
	}{
		{restricted, domain.ErrCredentialRestricted},
		{workflow.ActionActor{Subject: "lead-1"}, domain.ErrMissingRight},
		{workflow.ActionActor{Issuer: person.Issuer, Subject: "lead-1"}, domain.ErrMissingRight},
		{workflow.ActionActor{Issuer: lead.Issuer, Subject: "lead-1", Person: true}, domain.ErrMissingRight},
	} {
		if _, err := e.svc.Approve(t.Context(), tc.actor, change); !errors.Is(err, tc.want) {
			t.Errorf("approve as %s %s: %v", tc.actor.Issuer, tc.actor.Subject, err)
		}
	}
	e.publish(lead, change)
	if err := e.svc.UpdateText(t.Context(), restricted, "wi-1", "Title", "Body"); !errors.Is(err, domain.ErrCredentialRestricted) || len(e.c.texts) != 0 {
		t.Errorf("text: %v, %v", err, e.c.texts)
	}
}

// Vector agent-issuer-no-fallback, for publications.
func TestRefusedAgentIsNotSentAsSomebodyElse(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPush = func() error {
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED, "unknown issuer")
	}
	p := e.publish(lead, change)
	e.svc.RunOnce(t.Context())
	if p.State != waiting || !strings.Contains(p.Detail, "unknown issuer") || len(e.c.pushes) != 1 || len(e.c.prs) != 0 {
		t.Fatalf("publication = %v, pushes = %v", p, e.c.pushes)
	}
}

func TestApproveRefuses(t *testing.T) {
	first := change
	first.HeadBranch, first.CreateDefaultBranch = "main", true
	trunk := change
	trunk.HeadBranch = "main"
	for _, tc := range []struct {
		name  string
		mode  domain.PublicationApprovalMode
		merge domain.MergePolicy
		fork  bool
		actor workflow.ActionActor
		c     publication.Change
		want  commonv1.ProvisioningErrorCode
	}{
		{"agent without standing consent", byHuman, upstream, true, lead, change, consentMissing},
		{"default branch", byLead, leads, false, person, trunk, mergeDenied},
		{"upstream only without a fork", byLead, upstream, false, person, change, mergeDenied},
		{"first-push-never-to-a-fork", byLead, upstream, true, person, first, mergeDenied},
		{"first push by an agent with HUMAN_ONLY", byLead, humans, false, lead, first, mergeDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.mode, tc.merge, tc.fork)
			if _, err := e.svc.Approve(t.Context(), tc.actor, tc.c); provisioning.CodeOf(err) != tc.want {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if len(e.c.pushes) != 0 {
				t.Error("something was pushed")
			}
		})
	}
}

// Vector first-push.
func TestFirstPush(t *testing.T) {
	first := change
	first.HeadBranch, first.CreateDefaultBranch = "main", true
	e := newEnv(t, byLead, leads, false)
	p := e.publish(lead, first)
	if len(e.c.pushes) != 1 || !e.c.pushes[0].CreateDefaultBranch || e.c.pushes[0].Context.Target.RepoID != "gh-900" || len(e.c.prs) != 0 || p.PublishedSHA != sha1 {
		t.Fatalf("pushes = %v, publication = %v", e.c.pushes, p)
	}
}

func TestUpdateText(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	update := func(title string) error { return e.svc.UpdateText(t.Context(), lead, "wi-1", title, "Body") }
	if err := update("Too early"); err == nil || len(e.c.texts) != 0 {
		t.Fatalf("without a pull request: %v", err)
	}
	e.publish(lead, change)
	e.c.onText = func() error { return provisioning.ErrNoAnswer }
	if err := update("Better title"); err == nil {
		t.Fatal("a lost answer counts as done")
	}
	e.c.onText = nil
	for _, title := range []string{"Better title", "Other title", "Better title"} {
		e.must(update(title))
	}
	var keys []string
	for _, r := range e.c.texts {
		keys = append(keys, r.IdempotencyKey)
	}
	if len(keys) != 4 || keys[0] != keys[1] || keys[1] == keys[2] || keys[3] == keys[1] || keys[3] == keys[2] {
		t.Errorf("keys = %q", keys)
	}
	r := e.c.texts[1]
	if c := r.Context; c.ActorIssuer != lead.Issuer || c.ActorSubject != "lead-1" || c.ActorKind != domain.ActingPrincipalAgent || c.Target.RepoID != "gh-900" ||
		c.Target.PRNumber == nil || *c.Target.PRNumber != 42 || c.Target.ExpectedHeadSHA != sha1 || r.PublishGrantID != "grant-1" || r.ExpectedGrantRevision != 2 ||
		r.Content.Title != "Better title" || r.Content.ContentSHA256 != publication.ContentSHA256("Better title", "Body") {
		t.Errorf("request = %v", r)
	}
	p, _, err := e.store.GetItemPublication(t.Context(), "wi-1")
	if err != nil || p.State != prOpen || p.Approval.PRTitle != "Better title" || p.PublishedSHA != sha1 {
		t.Errorf("publication = %v, %v", p, err)
	}

	// An agent needs the standing consent for this too.
	e.setPolicy(1, byHuman, "grant-1", true)
	if err := update("Without consent"); provisioning.CodeOf(err) != consentMissing || len(e.c.texts) != 4 {
		t.Errorf("without consent: %v", err)
	}
}

// Vector consent-revoked-before-pr.
func TestConsentRevokedBeforePR(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPush = func() error {
		_, err := e.svc.Revoke(t.Context(), "ins-1", "k-revoke", person)
		return err
	}
	p := e.publish(lead, change)
	if p.State != notOpened || p.PublishedSHA != sha1 || p.PRNumber != nil || len(e.c.prs) != 0 {
		t.Fatalf("publication = %v, %d pull requests", p, len(e.c.prs))
	}
	if _, err := e.svc.Approve(t.Context(), person, change); provisioning.CodeOf(err) != consentMissing {
		t.Errorf("approval after the revocation: %v", err)
	}
}

// The check runs before the push and again before the pull request.
func TestCheckStopsPublication(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	refused := errors.New("not this revision")
	var answer error
	e.svc.WithCheck(func(_ context.Context, id string, _ domain.PublicationApproval) error {
		if id != "wi-1" {
			t.Errorf("checked %s", id)
		}
		return answer
	})
	_, err := e.svc.Approve(t.Context(), lead, change)
	e.must(err)
	answer = refused
	if _, err := e.svc.Publish(t.Context(), "wi-1"); !errors.Is(err, refused) || len(e.c.pushes) != 0 {
		t.Fatalf("%v, %d pushes", err, len(e.c.pushes))
	}
	answer = nil
	e.c.onPush = func() error { answer = refused; return nil }
	if _, err := e.svc.Publish(t.Context(), "wi-1"); !errors.Is(err, refused) || len(e.c.pushes) != 1 || len(e.c.prs) != 0 {
		t.Fatalf("%v, %d pushes, %d pull requests", err, len(e.c.pushes), len(e.c.prs))
	}
	answer = nil
	if p, err := e.svc.Publish(t.Context(), "wi-1"); err != nil || p.State != prOpen {
		t.Fatalf("%v, %v", p, err)
	}
}

// The check also runs before a request whose answer was lost is sent again, and gets
// the stored approval.
func TestCheckStopsResend(t *testing.T) {
	first := change
	first.HeadBranch, first.CreateDefaultBranch = "main", true
	e := newEnv(t, byLead, leads, false)
	e.c.onPush = func() error { return domain.ErrOutcomeUnknown }
	e.publish(lead, first)
	e.c.onPush = nil
	allowed := false
	e.svc.WithCheck(func(_ context.Context, id string, a domain.PublicationApproval) error {
		if id != "wi-1" || a.HeadBranch != "main" || a.HeadSHA != sha1 || !a.CreateDefaultBranch {
			t.Errorf("checked %s, %+v", id, a)
		}
		if !allowed {
			return errors.New("not this destination")
		}
		return nil
	})
	e.svc.RunOnce(t.Context())
	if len(e.c.pushes) != 1 {
		t.Fatalf("%d pushes", len(e.c.pushes))
	}
	allowed = true
	e.svc.RunOnce(t.Context())
	if p, _, err := e.store.GetItemPublication(t.Context(), "wi-1"); err != nil || p.PublishedSHA != sha1 || len(e.c.pushes) != 2 {
		t.Fatalf("%+v, %v, %d pushes", p, err, len(e.c.pushes))
	}
}

// Vectors publication-target-drift and approval-stale-head.
func TestCombineRefuses(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPush = func() error { return provisioning.Errorf(needsConfirm, "the target changed") }
	if p := e.publish(lead, change); p.State != waiting || p.PublishedSHA != "" || p.Approval != nil || len(e.c.prs) != 0 {
		t.Fatalf("after drift = %v", p)
	}
	e.c.onPush = nil
	e.c.onPR = func() error { return provisioning.Errorf(headChanged, "the head moved") }
	if p := e.publish(lead, change); p.State != notOpened || p.PRNumber != nil {
		t.Fatalf("after a moved head = %v", p)
	}
	// The new head needs its own approval, and gets its own operations.
	e.c.onPR = nil
	next := change
	next.HeadSHA = sha2
	if p := e.publish(lead, next); p.State != prOpen || p.PublishedSHA != sha2 {
		t.Fatalf("new head = %v", p)
	}
}

func TestPolicyChangeVoidsApproval(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	_, err := e.svc.Approve(t.Context(), lead, change)
	e.must(err)
	e.setPolicy(1, byLead, "grant-2", true)
	p, err := e.svc.Publish(t.Context(), "wi-1")
	e.must(err)
	if p.State != waiting || len(e.c.pushes) != 0 {
		t.Fatalf("publication = %v, pushes %v", p, e.c.pushes)
	}
}

func TestLostAnswerUsesTheSameKey(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	e.c.onPR = func() error { return fmt.Errorf("%w: connection reset", domain.ErrOutcomeUnknown) }
	if p := e.publish(lead, change); p.State != unknown {
		t.Fatalf("publication = %v", p)
	}
	if _, err := e.svc.Approve(t.Context(), lead, change); err == nil {
		t.Fatal("approved again while the outcome is open")
	}
	e.c.onPR = nil
	e.svc.RunOnce(t.Context())
	p, _, err := e.store.GetItemPublication(t.Context(), "wi-1")
	e.must(err)
	if p.State != prOpen || p.PRNumber == nil || *p.PRNumber != 42 || len(e.c.prs) != 2 || e.c.prs[0].IdempotencyKey != e.c.prs[1].IdempotencyKey || len(e.c.pushes) != 1 {
		t.Fatalf("publication = %v, %d calls", p, len(e.c.prs))
	}
}

// Vector publication-revoked-sync-stays: repeated with the same key until it is
// confirmed, only for the grant of then.
func TestRevocationRepeats(t *testing.T) {
	e := newEnv(t, byLead, upstream, true)
	p, err := e.svc.Revoke(t.Context(), "ins-1", "k-revoke", person)
	e.must(err)
	if p.ApprovalMode != byHuman || p.ConsentRevokedAt.IsZero() || !p.RevocationConfirmedAt.IsZero() {
		t.Fatalf("policy = %v", p)
	}
	answers := []func() (domain.ForgeOperationState, error){
		func() (domain.ForgeOperationState, error) { return 0, domain.ErrOutcomeUnknown },
		func() (domain.ForgeOperationState, error) {
			return domain.ForgeOperationRunning, nil
		},
		func() (domain.ForgeOperationState, error) { return succeeded, nil },
	}
	for i, answer := range answers {
		if i == 1 {
			e.setPolicy(2, byLead, "grant-2", true)
		}
		e.c.revoke = answer
		e.svc.RunOnce(t.Context())
	}
	e.svc.RunOnce(t.Context()) // confirmed: no more calls
	if len(e.c.revokes) != 3 {
		t.Fatalf("%d calls", len(e.c.revokes))
	}
	keys := []string{}
	for _, r := range e.c.revokes {
		if r.ForgeGrantID != "grant-1" || r.ActorSubject != "person-1" || r.TeamID != "team-a" || r.RepoID != "102" {
			t.Errorf("request = %v", r)
		}
		keys = append(keys, r.IdempotencyKey)
	}
	if len(slices.Compact(keys)) != 1 {
		t.Errorf("keys = %v", keys)
	}
	p, err = e.store.GetPublicationPolicy(t.Context(), "ins-1")
	e.must(err)
	if p.PublishGrantID != "grant-2" || p.ApprovalMode != byLead || !p.ConsentRevokedAt.IsZero() {
		t.Errorf("the new grant was touched: %v", p)
	}
}
