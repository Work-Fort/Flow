// SPDX-License-Identifier: Apache-2.0
package provisioning_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/provisioning"
)

const (
	denied      = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_DELEGATION_DENIED
	unavailable = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_UNAVAILABLE
	confirm     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_CONFIRMATION_REQUIRED
	consumed    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_PLAN_CONSUMED
	expired     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_PLAN_EXPIRED
	conflict    = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT
	inProgress  = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OPERATION_IN_PROGRESS
	unknown     = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_OUTCOME_UNKNOWN
	inUse       = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE
	badAudience = commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_AUDIENCE_UNSUPPORTED

	team    = commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM
	members = commonv1.AudienceScope_AUDIENCE_SCOPE_MEMBERS
)

type sent struct {
	path string
	req  proto.Message
}

// fake stands for Hive, Combine, Sharkfin and Flow's own part. Like them it
// replays a create by its key.
type fake struct {
	mu      sync.Mutex
	calls   []sent
	digest  string
	created map[string]string // key to ID
	// before runs before a call, without the lock. An error is the answer.
	before func(path string, req proto.Message) error
	// lose drops the answer of the next create with this path.
	lose string
	// edit changes an answer before it is given.
	edit    func(path string, req, resp proto.Message)
	imports *combinev1.ImportOperation
	enabled []string
}

func (f *fake) called(part string) []sent {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sent
	for _, c := range f.calls {
		if strings.Contains(c.path, part) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fake) create(key, id string) string {
	if have := f.created[key]; have != "" {
		return have
	}
	f.created[key] = id
	return id
}

func (f *fake) enter(path string, req proto.Message) error {
	f.mu.Lock()
	f.calls = append(f.calls, sent{path, proto.Clone(req)})
	before := f.before
	f.mu.Unlock()
	if before != nil {
		return before(path, req)
	}
	return nil
}

func (f *fake) Call(_ context.Context, _, path string, req, resp proto.Message) error {
	if err := f.enter(path, req); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	audience := &commonv1.EffectiveAudience{Scope: team, Digest: f.digest, HumanCount: 3}
	stale := func(digest string) error {
		if digest != f.digest {
			return provisioning.Errorf(confirm, "the audience changed")
		}
		return nil
	}
	switch q := req.(type) {
	case *hivev1.PreviewProjectProvisioningRequest:
		r := resp.(*hivev1.PreviewProjectProvisioningResponse)
		r.Audience = audience
		for _, a := range q.GetAgents() {
			r.Agents = append(r.Agents, &hivev1.PlannedAgentReadiness{AgentId: a.GetAgentId(), Ready: true})
		}
	case *combinev1.PreviewRepoProvisioningRequest:
		r := resp.(*combinev1.PreviewRepoProvisioningResponse)
		r.NameAvailable, r.Audience, r.CanPublish = true, audience, true
	case *sharkfinv1.PreviewChannelProvisioningRequest:
		r := resp.(*sharkfinv1.PreviewChannelProvisioningResponse)
		r.NameAvailable, r.Audience = true, audience
	case *hivev1.ProvisionProjectRequest:
		r := resp.(*hivev1.ProvisionProjectResponse)
		r.Project, r.Revision = &hivev1.ProjectRecord{Id: f.create(q.GetIdempotencyKey(), "prj-1"), Name: q.GetProject().GetName()}, 1
	case *hivev1.ProvisionAgentRequest:
		r := resp.(*hivev1.ProvisionAgentResponse)
		r.Agent, r.Revision = &hivev1.AgentRecord{Id: f.create(q.GetIdempotencyKey(), q.GetAgent().GetId())}, 1
	case *hivev1.ProvisionAgentRuntimeRequest:
	case *combinev1.ProvisionRepoRequest:
		if err := stale(q.GetExpectedAudienceDigest()); err != nil {
			return err
		}
		r := resp.(*combinev1.ProvisionRepoResponse)
		r.Repo, r.Revision = &combinev1.Repo{Id: f.create(q.GetIdempotencyKey(), "101"), Name: q.GetRepo().GetName()}, 1
		if id := q.GetForgeGrantId(); id != "" {
			r.ForgeGrant = &combinev1.ForgeGrant{GrantId: id, Revision: 2, Target: &combinev1.ForgeGrantTarget{Provider: "github", Name: "acme/orbit"}}
		}
	case *combinev1.StartImportRequest:
		f.create(q.GetIdempotencyKey(), "op")
		resp.(*combinev1.StartImportResponse).Operation = proto.Clone(f.imports).(*combinev1.ImportOperation)
	case *combinev1.GetImportRequest:
		resp.(*combinev1.GetImportResponse).Operation = proto.Clone(f.imports).(*combinev1.ImportOperation)
	case *combinev1.CancelImportRequest:
		resp.(*combinev1.CancelImportResponse).Operation = proto.Clone(f.imports).(*combinev1.ImportOperation)
	case *combinev1.ResumeImportRequest:
		if err := stale(q.GetExpectedAudienceDigest()); err != nil {
			return err
		}
		f.imports.State, f.imports.Repo, f.imports.Revision = combinev1.ImportState_IMPORT_STATE_PUBLISHED, &combinev1.Repo{Id: "101", Name: "orbit"}, 1
		resp.(*combinev1.ResumeImportResponse).Operation = proto.Clone(f.imports).(*combinev1.ImportOperation)
	case *sharkfinv1.ProvisionChannelRequest:
		if err := stale(q.GetExpectedAudienceDigest()); err != nil {
			return err
		}
		r := resp.(*sharkfinv1.ProvisionChannelResponse)
		r.Channel, r.Revision = &sharkfinv1.CreateChannelResponse{Uuid: f.create(q.GetIdempotencyKey(), "chn-1"), Name: "orbit"}, 1
	case *hivev1.ConditionalDeleteAgentRequest:
		resp.(*hivev1.ConditionalDeleteAgentResponse).State = commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED
	case *hivev1.ConditionalDeleteProjectRequest, *combinev1.ConditionalDeleteRepoRequest, *sharkfinv1.ConditionalArchiveChannelRequest:
	default:
		return fmt.Errorf("unexpected call %s", path)
	}
	if f.edit != nil {
		f.edit(path, req, resp)
	}
	if f.lose != "" && strings.HasSuffix(path, f.lose) {
		f.lose = ""
		return provisioning.ErrNoAnswer
	}
	return nil
}

func (f *fake) ProvisionProject(_ context.Context, _ string, req *flowv1.ProvisionFlowProjectRequest) (*flowv1.ProvisionFlowProjectResponse, bool, error) {
	return &flowv1.ProvisionFlowProjectResponse{Project: &flowv1.FlowProject{Id: "fp-1"}, Revision: 1}, true, f.enter("flow:project", req)
}

func (f *fake) ProvisionInstance(_ context.Context, _ string, req *flowv1.ProvisionWorkflowInstanceRequest) (*flowv1.ProvisionWorkflowInstanceResponse, bool, error) {
	return &flowv1.ProvisionWorkflowInstanceResponse{Instance: &flowv1.WorkflowInstance{Id: "ins-1"}, Revision: 1}, true, f.enter("flow:board", req)
}

func (f *fake) DeleteProject(_ context.Context, _ string, req *flowv1.ConditionalDeleteFlowProjectRequest) (*flowv1.ConditionalDeleteFlowProjectResponse, error) {
	return &flowv1.ConditionalDeleteFlowProjectResponse{}, f.enter("flow:delete-project", req)
}

func (f *fake) DeleteInstance(_ context.Context, _ string, req *flowv1.ConditionalDeleteWorkflowInstanceRequest) (*flowv1.ConditionalDeleteWorkflowInstanceResponse, error) {
	return &flowv1.ConditionalDeleteWorkflowInstanceResponse{}, f.enter("flow:delete-board", req)
}

func (f *fake) EnableInstance(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled = append(f.enabled, id)
	return nil
}

type rig struct {
	*provisioning.Engine
	t      *testing.T
	f      *fake
	store  domain.Store
	cfg    provisioning.Config
	now    time.Time
	auth   error
	events []*flowv1.ProjectProvisioningProgressEvent
	n      int
}

var (
	ctx = context.Background()
	who = provisioning.Person{Issuer: "https://id.example.test", Subject: "person-1"}
)

func newRig(t *testing.T) *rig {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	r := &rig{t: t, store: store, now: time.Now().UTC(), f: &fake{digest: "aud-1", created: map[string]string{}}}
	var mu sync.Mutex
	r.cfg = provisioning.Config{
		Store: store, Services: r.f, Flow: r.f,
		Authorize:  func(context.Context, string, string, string) error { return r.auth },
		CheckBoard: func(context.Context, string) error { return nil },
		NewID: func(p string) string {
			mu.Lock()
			defer mu.Unlock()
			r.n++
			return fmt.Sprintf("%s-%d", p, r.n)
		},
		Publish: func(_ *domain.ProvisioningRun, ev *flowv1.ProjectProvisioningProgressEvent) {
			r.events = append(r.events, ev)
		},
		Now:     func() time.Time { return r.now },
		Backoff: func(int) time.Duration { return time.Second },
	}
	r.Engine = provisioning.New(r.cfg)
	return r
}

func choices() *flowv1.ProjectChoices {
	return &flowv1.ProjectChoices{
		TeamId: "team-a", DisplayName: "Orbit", Slug: "orbit",
		Repository: &flowv1.RepositoryChoice{Name: "orbit", Source: &flowv1.RepositoryChoice_Empty{Empty: &flowv1.EmptyRepositorySource{}}, Audience: team, MergePolicy: commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES},
		Channel:    &flowv1.ChannelChoice{Name: "orbit", Audience: team, Handle: "orbit"},
		Board:      &flowv1.BoardChoice{Name: "Orbit", TemplateId: "sdlc"},
		Agents:     []*flowv1.AgentChoice{{AgentId: "agt-lead", Name: "lead", RoleId: "r1"}, {AgentId: "agt-dev", Name: "dev", RoleId: "r2"}},
	}
}

func importing(ref string) *flowv1.ProjectChoices {
	c := &flowv1.ProjectChoices{TeamId: "team-a", Slug: "orbit", Repository: choices().Repository}
	c.Repository.Source = &flowv1.RepositoryChoice_ImportRef{ImportRef: ref}
	return c
}

func (r *rig) plan(c *flowv1.ProjectChoices) *flowv1.PlanProjectResponse {
	r.t.Helper()
	p, err := r.Plan(ctx, who, &flowv1.PlanProjectRequest{Choices: c})
	if err != nil {
		r.t.Fatal(err)
	}
	return p
}

func (r *rig) start(c *flowv1.ProjectChoices) string {
	r.t.Helper()
	run, created, err := r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: r.plan(c).GetPlanId(), ClientRequestId: "click-1"})
	if err != nil || !created {
		r.t.Fatalf("start = %v, %v", created, err)
	}
	return run.GetRunId()
}

// advance runs what is due, for as long as waiting changes something.
func (r *rig) advance(id string) *flowv1.ProjectProvisioningRun {
	r.t.Helper()
	for range 40 {
		if err := r.Advance(ctx, id); err != nil {
			r.t.Fatal(err)
		}
		r.now = r.now.Add(4 * time.Second)
	}
	return r.run(id)
}

func (r *rig) run(id string) *flowv1.ProjectProvisioningRun {
	r.t.Helper()
	run, err := r.Get(ctx, who, id)
	if err != nil {
		r.t.Fatal(err)
	}
	return run
}

func (r *rig) cancel(id string) *flowv1.ProjectProvisioningRun {
	r.t.Helper()
	if _, err := r.Cancel(ctx, who, id, &flowv1.CancelProjectProvisioningRequest{IdempotencyKey: "k-cancel"}); err != nil {
		r.t.Fatal(err)
	}
	return r.advance(id)
}

func step(run *flowv1.ProjectProvisioningRun, id string) *flowv1.ProjectProvisioningStep {
	for _, s := range run.GetSteps() {
		if s.GetStepId() == id {
			return s
		}
	}
	return nil
}

func wantState(t *testing.T, run *flowv1.ProjectProvisioningRun, want string) {
	t.Helper()
	if got := strings.TrimPrefix(run.GetState().String(), "PROVISIONING_RUN_STATE_"); got != want {
		t.Fatalf("run is %s, want %s: %v", got, want, run)
	}
}

func wantCode(t *testing.T, err error, want commonv1.ProvisioningErrorCode) {
	t.Helper()
	if got := provisioning.CodeOf(err); got != want {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func TestRunSetsUpEverythingInOrder(t *testing.T) {
	r := newRig(t)
	id := r.start(choices())
	run := r.advance(id)
	wantState(t, run, "SUCCEEDED")
	var order []string
	for _, c := range r.f.calls {
		if !strings.Contains(c.path, "preview") {
			order = append(order, c.path)
		}
	}
	want := []string{
		"/v1/provisioning/projects", "/v1/provisioning/agents", "/v1/provisioning/agents/agt-lead/runtime", "/v1/provisioning/agents", "/v1/provisioning/agents/agt-dev/runtime",
		"/api/v1/provisioning/repos", "/api/v1/provisioning/channels", "flow:project", "flow:board",
	}
	if !slices.Equal(order, want) {
		t.Errorf("calls = %q, want %q", order, want)
	}
	if run.GetProjectId() != "prj-1" || step(run, "channel").GetResources()[0].GetCreateRevision() != 1 || run.GetFinishedAt() == nil {
		t.Errorf("run = %v", run)
	}
	if !slices.Equal(r.f.enabled, []string{"ins-1"}) {
		t.Errorf("enabled boards = %q", r.f.enabled)
	}
	dev := r.f.called("/v1/provisioning/agents")[2].req.(*hivev1.ProvisionAgentRequest)
	if dev.GetAgent().GetLeadId() != "agt-lead" || dev.GetProjectId() != "prj-1" || dev.GetContext().GetStepId() != "agent-agt-dev" || dev.GetContext().GetRunId() != id {
		t.Errorf("dev agent = %v", dev)
	}
	for i, ev := range r.events {
		if ev.GetEventVersion() != int64(i+1) {
			t.Fatalf("event %d has version %d", i, ev.GetEventVersion())
		}
	}
	if last := r.events[len(r.events)-1]; last.GetEventVersion() != run.GetEventVersion() || last.GetType() != "project_provisioning" {
		t.Errorf("last event = %v, run has version %d", last, run.GetEventVersion())
	}
}

// The board gets the repository, its Lead, and the grant as Combine bound it.
func TestBoardGetsTheBoundGrant(t *testing.T) {
	r := newRig(t)
	c := choices()
	c.Repository.ForgeGrantId = "grant-1"
	c.Repository.PublicationTarget = &flowv1.PublicationTarget{Provider: "github", UpstreamRepoId: "gh-900", UpstreamBaseRef: "main"}
	wantState(t, r.advance(r.start(c)), "SUCCEEDED")
	b := r.f.called("flow:board")[0].req.(*flowv1.ProvisionWorkflowInstanceRequest)
	if p := b.GetPublicationPolicy(); p.GetPublishGrantId() != "grant-1" || p.GetPublishGrantRevision() != 2 || p.GetTarget().GetUpstreamRepoId() != "gh-900" {
		t.Errorf("policy = %v", p)
	}
	ics := b.GetInstance().GetIntegrationConfigs()
	if len(ics) != 2 || ics[0].GetAdapterType() != "combine" || ics[0].GetConfig().AsMap()["repo"] != "orbit" || ics[1].GetConfig().AsMap()["repo"] != "acme/orbit" {
		t.Errorf("configs = %v", ics)
	}
	if b.GetInstance().GetLead() != "agt-lead" {
		t.Errorf("lead = %q", b.GetInstance().GetLead())
	}

	r = newRig(t)
	wantState(t, r.advance(r.start(choices())), "SUCCEEDED")
	b = r.f.called("flow:board")[0].req.(*flowv1.ProvisionWorkflowInstanceRequest)
	if p := b.GetPublicationPolicy(); p == nil || p.GetPublishGrantId() != "" || p.GetTarget() != nil {
		t.Errorf("policy without a target = %v", p)
	}
}

func TestStartDoubleClick(t *testing.T) { // start-double-click
	r := newRig(t)
	plan := r.plan(choices()).GetPlanId()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Go(func() {
			_, _, errs[i] = r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: plan, ClientRequestId: fmt.Sprintf("click-%d", i)})
		})
	}
	wg.Wait()
	started := 0
	for _, err := range errs {
		if err == nil {
			started++
		} else {
			wantCode(t, err, consumed)
		}
	}
	if ids, err := r.store.ListOpenProvisioningRuns(ctx); started != 1 || err != nil || len(ids) != 1 {
		t.Errorf("%d started, runs = %v, %v", started, ids, err)
	}
}

func TestStartExpiryAndReplay(t *testing.T) { // start-replay-after-expiry, start-new-after-expiry
	r := newRig(t)
	first, second := r.plan(choices()).GetPlanId(), r.plan(choices()).GetPlanId()
	req := &flowv1.StartProjectProvisioningRequest{PlanId: first, ClientRequestId: "click-1"}
	run, _, err := r.Start(ctx, who, req)
	if err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(time.Hour)
	again, created, err := r.Start(ctx, who, req)
	if err != nil || created || again.GetRunId() != run.GetRunId() {
		t.Fatalf("replay = %v, %v, %v", again, created, err)
	}
	_, _, err = r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: second, ClientRequestId: "click-9"})
	wantCode(t, err, expired)
	_, _, err = r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: second, ClientRequestId: "click-1"})
	wantCode(t, err, conflict)
	r.auth = provisioning.Errorf(denied, "no")
	_, _, err = r.Start(ctx, who, req)
	wantCode(t, err, denied)
}

func TestStartNeedsTheConfirmedAudience(t *testing.T) { // start-audience-drift
	r := newRig(t)
	req := &flowv1.StartProjectProvisioningRequest{PlanId: r.plan(choices()).GetPlanId(), ClientRequestId: "click-1"}
	r.f.digest = "aud-2"
	_, _, err := r.Start(ctx, who, req)
	wantCode(t, err, confirm)
	r.f.digest = "aud-1"
	if _, created, err := r.Start(ctx, who, req); err != nil || !created {
		t.Fatalf("the plan was used up: %v", err)
	}
	_, _, err = r.Start(ctx, provisioning.Person{Issuer: "https://other.example.test", Subject: who.Subject}, req)
	wantCode(t, err, denied) // delegation-issuer-mismatch
}

func TestPlanBlocksMembersRepository(t *testing.T) { // repo-audience-members-refused
	r := newRig(t)
	c := choices()
	c.Repository.Audience = members
	p := r.plan(c)
	i := slices.IndexFunc(p.GetComponents(), func(c *flowv1.ComponentPlan) bool { return c.GetComponentId() == "repository" })
	repo := p.GetComponents()[i]
	if p.GetCanStart() || repo.GetAvailability() != flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_BLOCKED ||
		repo.GetBlockedReasons()[0].GetCode() != "isolation_unsupported" || repo.GetAudience() != nil || p.GetChoices().GetRepository().GetAudience() != members {
		t.Errorf("plan = %v", p)
	}
	_, _, err := r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: p.GetPlanId(), ClientRequestId: "c"})
	wantCode(t, err, confirm)
}

func TestPlanShowsOlderAndMissingServices(t *testing.T) {
	r := newRig(t)
	r.f.before = func(path string, _ proto.Message) error {
		switch {
		case strings.HasPrefix(path, "/api/v1/provisioning/channels"):
			return provisioning.ErrUnsupported
		case strings.HasPrefix(path, "/api/v1/provisioning/preview"):
			return provisioning.ErrNoAnswer
		}
		return nil
	}
	p := r.plan(choices())
	got := map[string]flowv1.ComponentAvailability{}
	for _, c := range p.GetComponents() {
		got[c.GetComponentId()] = c.GetAvailability()
	}
	if p.GetCanStart() || got["channel"] != flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNSUPPORTED || got["repository"] != flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNAVAILABLE {
		t.Errorf("availability = %v", got)
	}
}

func TestLostAnswerIsReconciledWithTheSameKey(t *testing.T) { // unknown-outcome-reconciles
	r := newRig(t)
	id := r.start(choices())
	r.f.lose = "/v1/provisioning/projects"
	if err := r.Advance(ctx, id); err != nil {
		t.Fatal(err)
	}
	if s := step(r.run(id), "project"); s.GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_UNKNOWN_OUTCOME {
		t.Fatalf("step = %v", s)
	}
	// A restart in between changes nothing.
	r.Engine = provisioning.New(r.cfg)
	wantState(t, r.advance(id), "SUCCEEDED")
	calls := r.f.called("/v1/provisioning/projects")
	if len(calls) != 2 || !proto.Equal(calls[0].req, calls[1].req) {
		t.Errorf("project calls = %v", calls)
	}
}

func TestDirectoryLagIsTriedAgain(t *testing.T) { // team-missing-in-directory
	r := newRig(t)
	left := 3
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/api/v1/provisioning/channels" && left > 0 {
			left--
			return provisioning.Errorf(unavailable, "the team is not in the directory yet")
		}
		return nil
	}
	wantState(t, r.advance(r.start(choices())), "SUCCEEDED")
	calls := r.f.called("/provisioning/channels")
	calls = slices.DeleteFunc(calls, func(c sent) bool { return strings.HasSuffix(c.path, "preview") })
	if len(calls) != 4 || !proto.Equal(calls[0].req, calls[3].req) {
		t.Errorf("%d channel calls, want 4 equal ones", len(calls))
	}
}

func TestAudienceDriftWaitsForThePerson(t *testing.T) { // step-confirmation-stale, step-retry-is-not-confirmation
	r := newRig(t)
	id := r.start(choices())
	r.f.digest = "aud-2"
	run := r.advance(id)
	wantState(t, run, "WAITING_FOR_USER")
	if run.GetWaitingReason() == "" || step(run, "channel").GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_WAITING_FOR_USER {
		t.Fatalf("run = %v", run)
	}
	repos := len(r.f.called("/provisioning/repos"))
	_, err := r.Retry(ctx, who, id, "repository", &flowv1.RetryProjectStepRequest{IdempotencyKey: "k-retry"})
	wantCode(t, err, confirm)

	refresh := func(key string) *flowv1.ProjectStepConfirmation {
		c, created, err := r.RefreshConfirmation(ctx, who, id, "repository", &flowv1.RefreshProjectStepConfirmationRequest{IdempotencyKey: key})
		if err != nil || !created {
			t.Fatalf("refresh = %v, %v", created, err)
		}
		return c
	}
	accept := func(who provisioning.Person, key, cnf string) error {
		_, err := r.Confirm(ctx, who, id, "repository", &flowv1.ConfirmProjectStepRequest{IdempotencyKey: key, ConfirmationId: cnf})
		return err
	}
	first := refresh("k-1")
	if first.GetAudience().GetDigest() != "aud-2" || first.GetProposedInputs().GetAudience() != team || first.GetStepRevision() != step(run, "repository").GetRevision() {
		t.Errorf("confirmation = %v", first)
	}
	if !proto.Equal(run, r.run(id)) {
		t.Error("a refresh changed the run")
	}
	r.f.digest = "aud-3"
	wantCode(t, accept(who, "k-2", first.GetConfirmationId()), confirm)
	second := refresh("k-3")
	wantCode(t, accept(provisioning.Person{Issuer: who.Issuer, Subject: "person-2"}, "k-4", second.GetConfirmationId()), confirm)
	r.now = r.now.Add(time.Hour)
	wantCode(t, accept(who, "k-5", second.GetConfirmationId()), confirm)
	third := refresh("k-6")
	if n := len(r.f.called("/provisioning/repos")); n != repos {
		t.Errorf("%d more repository calls before a confirmation", n-repos)
	}
	if err := accept(who, "k-7", third.GetConfirmationId()); err != nil {
		t.Fatal(err)
	}
	if err := accept(who, "k-7", third.GetConfirmationId()); err != nil {
		t.Errorf("replay = %v", err)
	}
	wantCode(t, accept(who, "k-8", third.GetConfirmationId()), confirm)
	wantCode(t, accept(who, "k-7", "cnf-other"), conflict)
	run = r.advance(id)
	if step(run, "repository").GetState() != commonv1.ProvisioningStepState_PROVISIONING_STEP_STATE_SUCCEEDED {
		t.Fatalf("repository = %v", step(run, "repository"))
	}
	calls := r.f.called("/provisioning/repos")
	a, b := calls[0].req.(*combinev1.ProvisionRepoRequest), calls[len(calls)-1].req.(*combinev1.ProvisionRepoRequest)
	if a.GetIdempotencyKey() == b.GetIdempotencyKey() || b.GetExpectedAudienceDigest() != "aud-3" || a.GetContext().GetStepId() != b.GetContext().GetStepId() {
		t.Errorf("repository calls = %v, %v", a, b)
	}
}

func waitingImport() *combinev1.ImportOperation {
	return &combinev1.ImportOperation{OperationId: "op-imp", State: combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION, Error: &commonv1.ProvisioningError{Code: confirm, Message: "changed"}}
}

func TestConfirmedImportIsResumed(t *testing.T) { // import-confirm-and-resume, import-audience-changed
	r := newRig(t)
	r.f.imports = waitingImport()
	id := r.start(importing("imp-1"))
	wantState(t, r.advance(id), "WAITING_FOR_USER")
	r.f.digest = "aud-2"
	c, _, err := r.RefreshConfirmation(ctx, who, id, "repository", &flowv1.RefreshProjectStepConfirmationRequest{IdempotencyKey: "k-refresh"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Confirm(ctx, who, id, "repository", &flowv1.ConfirmProjectStepRequest{IdempotencyKey: "k", ConfirmationId: c.GetConfirmationId()}); err != nil {
		t.Fatal(err)
	}
	r.f.lose = "/resume"
	run := r.advance(id)
	wantState(t, run, "SUCCEEDED")
	resumes := r.f.called("/imports/op-imp/resume")
	if len(resumes) != 2 || !proto.Equal(resumes[0].req, resumes[1].req) || resumes[0].req.(*combinev1.ResumeImportRequest).GetExpectedAudienceDigest() != "aud-2" {
		t.Errorf("resumes = %v", resumes)
	}
	if n := len(r.f.called("/provisioning/imports")) - len(r.f.called("/imports/op-imp")); n != 1 {
		t.Errorf("%d imports started, want 1", n)
	}
	// import-cancel-after-publish: nothing removes imported content.
	_, err = r.Cancel(ctx, who, id, &flowv1.CancelProjectProvisioningRequest{IdempotencyKey: "late"})
	if err != nil || len(r.f.called("conditional")) != 0 {
		t.Errorf("late cancel: %v", err)
	}
}

func TestReplacementImport(t *testing.T) { // import-replacement-blocked
	r := newRig(t)
	r.f.imports = waitingImport()
	id := r.start(importing("imp-1"))
	r.advance(id)
	refresh := func(key string) (*flowv1.ProjectStepConfirmation, error) {
		c, _, err := r.RefreshConfirmation(ctx, who, id, "repository", &flowv1.RefreshProjectStepConfirmationRequest{
			IdempotencyKey: key, ProposedInputs: &flowv1.ProjectStepInputs{Audience: team, ReplacementImportRef: "imp-2"}})
		return c, err
	}
	r.f.imports.State = combinev1.ImportState_IMPORT_STATE_UNKNOWN_OUTCOME
	_, err := refresh("k-1")
	wantCode(t, err, unknown)
	r.f.imports.State = combinev1.ImportState_IMPORT_STATE_FAILED
	_, err = refresh("k-2")
	wantCode(t, err, inProgress)
	r.f.imports.StagedDisposedAt = timestamppb.New(r.now)
	_, _, err = r.RefreshConfirmation(ctx, who, id, "repository", &flowv1.RefreshProjectStepConfirmationRequest{IdempotencyKey: "k-m", ProposedInputs: &flowv1.ProjectStepInputs{Audience: members, ReplacementImportRef: "imp-2"}})
	wantCode(t, err, badAudience)
	c, err := refresh("k-3")
	if err != nil {
		t.Fatal(err)
	}
	r.f.imports = &combinev1.ImportOperation{OperationId: "op-2", State: combinev1.ImportState_IMPORT_STATE_PUBLISHED, Repo: &combinev1.Repo{Id: "102"}, Revision: 1}
	if _, err := r.Confirm(ctx, who, id, "repository", &flowv1.ConfirmProjectStepRequest{IdempotencyKey: "k", ConfirmationId: c.GetConfirmationId()}); err != nil {
		t.Fatal(err)
	}
	wantState(t, r.advance(id), "SUCCEEDED")
	var refs, keys []string
	for _, c := range r.f.calls {
		if q, ok := c.req.(*combinev1.StartImportRequest); ok {
			refs, keys = append(refs, q.GetImportRef()), append(keys, q.GetIdempotencyKey())
		}
	}
	if !slices.Equal(refs, []string{"imp-1", "imp-2"}) || keys[0] == keys[1] {
		t.Errorf("imports = %q with keys %q", refs, keys)
	}
}

func TestLostRightsPauseTheRun(t *testing.T) { // delegation-stale-permission, stream-authorization-lost
	r := newRig(t)
	id := r.start(choices())
	r.auth = provisioning.Errorf(unavailable, "no directory")
	if err := r.Advance(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.auth = provisioning.Errorf(denied, "no")
	if err := r.Advance(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := len(r.f.called("/v1/provisioning/projects")); n != 0 {
		t.Errorf("%d creates without the right", n)
	}
	_, err := r.Get(ctx, who, id)
	wantCode(t, err, denied)
	row, _ := r.store.GetProvisioningRun(ctx, id)
	if r.MayRead(ctx, who, row) {
		t.Error("may still read the events")
	}
	if l, err := r.List(ctx, who, &flowv1.ListProjectProvisioningsRequest{}); err != nil || len(l.GetRuns()) != 0 {
		t.Errorf("list = %v, %v", l, err)
	}
	r.auth = nil
	wantState(t, r.run(id), "WAITING_FOR_USER")
	wantState(t, r.advance(id), "SUCCEEDED")
}

func TestCancelCleansUpInReverse(t *testing.T) { // cleanup-dev-before-lead, cleanup-project-kept-for-archived-channel
	r := newRig(t)
	block := true
	r.f.before = func(path string, _ proto.Message) error {
		if path == "flow:board" && block {
			return provisioning.Errorf(denied, "no")
		}
		return nil
	}
	id := r.start(choices())
	run := r.advance(id)
	wantState(t, run, "PARTIAL")
	from := len(r.f.calls)
	run = r.cancel(id)
	wantState(t, run, "CANCELLED")
	var got []string
	for _, c := range r.f.calls[from:] {
		got = append(got, c.path)
	}
	want := []string{
		"flow:delete-project", "/api/v1/provisioning/channels/chn-1/conditional-archive", "/api/v1/provisioning/repos/101/conditional-delete",
		"/v1/provisioning/agents/agt-dev/conditional-delete", "/v1/provisioning/agents/agt-lead/conditional-delete",
	}
	if !slices.Equal(got, want) {
		t.Errorf("cleanup = %q, want %q", got, want)
	}
	if len(run.GetRetained()) != 1 || run.GetRetained()[0].GetId() != "prj-1" || run.GetRetained()[0].GetReason() != commonv1.RetentionReason_RETENTION_REASON_IN_USE {
		t.Errorf("retained = %v", run.GetRetained())
	}
	create := r.f.called("/v1/provisioning/agents")
	del := r.f.called("agt-dev/conditional-delete")[0].req.(*hivev1.ConditionalDeleteAgentRequest)
	if del.GetExpectedRevision() != 1 || !slices.ContainsFunc(create, func(c sent) bool {
		q, ok := c.req.(*hivev1.ProvisionAgentRequest)
		return ok && q.GetAgent().GetId() == "agt-dev" && q.GetIdempotencyKey() == del.GetExpectedIdempotencyKey()
	}) {
		t.Errorf("cleanup = %v", del)
	}
}

func TestCancelReportsWhatItCantRemove(t *testing.T) { // older-service-unconditional-delete, cleanup-refused-keeps-certificate, cleanup-concurrent-use
	r := newRig(t)
	c := &flowv1.ProjectChoices{TeamId: "team-a", Slug: "orbit", Agents: choices().Agents, Repository: choices().Repository}
	fail := true
	r.f.before = func(path string, _ proto.Message) error {
		switch {
		case path == "/api/v1/provisioning/repos" && fail:
			return provisioning.Errorf(denied, "no")
		case strings.HasSuffix(path, "agt-dev/conditional-delete"):
			return provisioning.Errorf(inUse, "used")
		case strings.HasSuffix(path, "agt-lead/conditional-delete"):
			return provisioning.ErrUnsupported
		}
		return nil
	}
	id := r.start(c)
	r.advance(id)
	run := r.cancel(id)
	wantState(t, run, "CANCELLED")
	got := map[string]string{}
	for _, k := range run.GetRetained() {
		got[k.GetId()] = strings.TrimPrefix(k.GetReason().String(), "RETENTION_REASON_")
	}
	want := map[string]string{"agt-dev": "IN_USE", "agt-lead": "CLEANUP_UNSUPPORTED", "prj-1": "IN_USE"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("retained = %v, want %v", got, want)
	}
}

func TestCancelRemovesAnUnusedProject(t *testing.T) { // cleanup-unchanged
	r := newRig(t)
	c := &flowv1.ProjectChoices{TeamId: "team-a", Slug: "orbit", Agents: choices().Agents[:1]}
	r.f.before = func(path string, _ proto.Message) error {
		if strings.HasSuffix(path, "/runtime") {
			return provisioning.Errorf(denied, "no")
		}
		return nil
	}
	id := r.start(c)
	r.advance(id)
	run := r.cancel(id)
	wantState(t, run, "CANCELLED")
	if len(run.GetRetained()) != 0 || len(r.f.called("/projects/prj-1/conditional-delete")) != 1 {
		t.Errorf("retained = %v", run.GetRetained())
	}
}

func TestCancelWithAnUnknownOutcomeKeepsTheProject(t *testing.T) {
	r := newRig(t)
	c := &flowv1.ProjectChoices{TeamId: "team-a", Slug: "orbit", Repository: choices().Repository}
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/api/v1/provisioning/repos" {
			return provisioning.ErrNoAnswer
		}
		return nil
	}
	id := r.start(c)
	r.advance(id)
	run := r.cancel(id)
	wantState(t, run, "CANCELLED")
	if len(run.GetRetained()) != 2 || len(r.f.called("/projects/prj-1/conditional-delete")) != 0 {
		t.Errorf("retained = %v", run.GetRetained())
	}
}

func TestImportedContentStays(t *testing.T) { // import-cancel-after-publish
	r := newRig(t)
	r.f.imports = &combinev1.ImportOperation{OperationId: "op-1", State: combinev1.ImportState_IMPORT_STATE_RUNNING}
	id := r.start(importing("imp-1"))
	r.advance(id)
	// The cancel loses to the publication.
	r.f.imports.State, r.f.imports.Repo, r.f.imports.Revision = combinev1.ImportState_IMPORT_STATE_PUBLISHED, &combinev1.Repo{Id: "101", Name: "orbit"}, 1
	run := r.cancel(id)
	wantState(t, run, "CANCELLED")
	if len(r.f.called("conditional-delete")) != 0 || len(run.GetRetained()) != 2 ||
		run.GetRetained()[0].GetReason() != commonv1.RetentionReason_RETENTION_REASON_NEVER_REMOVED {
		t.Errorf("retained = %v", run.GetRetained())
	}
}

func TestRetry(t *testing.T) {
	r := newRig(t)
	fail := true
	r.f.before = func(path string, _ proto.Message) error {
		if path == "/api/v1/provisioning/channels" && fail {
			return provisioning.Errorf(denied, "no")
		}
		return nil
	}
	id := r.start(choices())
	wantState(t, r.advance(id), "PARTIAL")
	fail = false
	req := &flowv1.RetryProjectStepRequest{IdempotencyKey: "k"}
	if _, err := r.Retry(ctx, who, id, "channel", req); err != nil {
		t.Fatal(err)
	}
	wantState(t, r.advance(id), "SUCCEEDED")
	if _, err := r.Retry(ctx, who, id, "channel", req); err != nil {
		t.Errorf("replay = %v", err)
	}
	_, err := r.Retry(ctx, who, id, "nothing", &flowv1.RetryProjectStepRequest{IdempotencyKey: "k2"})
	if !errors.Is(err, domain.ErrNotFound) {
		t.Errorf("unknown step = %v", err)
	}
}

func TestListPages(t *testing.T) {
	r := newRig(t)
	for i := range 3 {
		if _, _, err := r.Start(ctx, who, &flowv1.StartProjectProvisioningRequest{PlanId: r.plan(choices()).GetPlanId(), ClientRequestId: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	req := &flowv1.ListProjectProvisioningsRequest{PageSize: 2}
	for range 2 {
		page, err := r.List(ctx, who, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range page.GetRuns() {
			got = append(got, run.GetClientRequestId())
		}
		req.PageToken = page.GetNextPageToken()
	}
	if len(got) != 3 || req.GetPageToken() != "" {
		t.Errorf("runs = %q, next = %q", got, req.GetPageToken())
	}
	if l, err := r.List(ctx, provisioning.Person{Issuer: who.Issuer, Subject: "person-2"}, req); err != nil || len(l.GetRuns()) != 0 {
		t.Errorf("another person sees %v, %v", l, err)
	}
}
