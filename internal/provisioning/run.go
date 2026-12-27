// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"github.com/charmbracelet/log"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	// pollInterval is how often open runs are looked at without a wake-up.
	pollInterval = 5 * time.Second
	// importPoll is how often a running import is read.
	importPoll = 3 * time.Second
	// maxTries is how often a refusal for now is tried again by itself.
	maxTries = 8
)

// Run goes on with open runs, those from before a restart included, until ctx
// ends. Nobody has to watch them.
func (e *Engine) Run(ctx context.Context) {
	tick := time.NewTicker(pollInterval)
	defer tick.Stop()
	for {
		ids, err := e.store.ListOpenProvisioningRuns(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn("list open provisioning runs", "err", err)
		}
		for _, id := range ids {
			e.mu.Lock()
			busy := e.active[id]
			e.active[id] = true
			e.mu.Unlock()
			if busy {
				continue
			}
			go func() {
				defer func() {
					e.mu.Lock()
					delete(e.active, id)
					e.mu.Unlock()
				}()
				if err := e.Advance(ctx, id); err != nil && ctx.Err() == nil {
					log.Warn("provisioning run", "run", id, "err", err)
				}
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-e.wake:
		}
	}
}

// Advance does everything of a run that is due now.
func (e *Engine) Advance(ctx context.Context, id string) error {
	for ctx.Err() == nil {
		more, err := e.advanceOnce(ctx, id)
		if err != nil || !more {
			return err
		}
	}
	return ctx.Err()
}

func (e *Engine) advanceOnce(ctx context.Context, id string) (more bool, err error) {
	r, err := e.store.GetProvisioningRun(ctx, id)
	if err != nil || r.Final {
		return false, err
	}
	rec, err := decodeRecord(r)
	if err != nil {
		return false, err
	}
	if rec.Run.m.GetState() == runCancelRequested {
		return e.cancelOnce(ctx, r, rec)
	}
	next := e.nextStep(rec)
	if next == "" && !rec.NoAuthority {
		if s, _ := rec.step(compBoard); s != nil && rec.allSucceeded() {
			if err := e.flow.EnableInstance(ctx, rec.resourceOf(compBoard).GetId()); err != nil {
				return false, err // tried again at the next tick
			}
		}
		_, err := e.update(ctx, id, func(_ *domain.ProvisioningRun, rec *record) error {
			before := rec.Run.m.GetState()
			if rec.settle(true); rec.Run.m.GetState() == before {
				return errNoChange
			}
			return nil
		})
		return false, err
	}
	// The rights count as they are now, before every step.
	who := Person{Issuer: r.ActorIssuer, Subject: r.ActorSubject}
	authErr := e.authorize(ctx, who, r.TeamID)
	if authErr != nil && CodeOf(authErr) != codeDenied {
		return false, nil // can't be found out now: look again at the next tick
	}
	if denied := authErr != nil; denied || rec.NoAuthority {
		_, err := e.update(ctx, id, func(_ *domain.ProvisioningRun, rec *record) error {
			if rec.NoAuthority == denied || rec.Run.m.GetState() == runCancelRequested {
				return errNoChange
			}
			rec.NoAuthority = denied
			rec.settleRun()
			return nil
		})
		return !denied, err
	}
	if rec.assignsLead(next) {
		if err := e.checkLeadSupport(ctx, r, rec); err != nil {
			return true, e.holdLeadStep(ctx, r, next, err)
		}
	}
	return true, e.runStep(ctx, r, next)
}

// nextStep returns a step that is due, or "".
func (e *Engine) nextStep(rec *record) string {
	now := e.now()
	for _, s := range rec.Run.m.GetSteps() {
		if rec.Steps[s.GetStepId()].NextAt.After(now) {
			continue
		}
		switch s.GetState() {
		case stepRunning, stepUnknown:
			return s.GetStepId()
		case stepPending:
			if rec.ready(s) {
				return s.GetStepId()
			}
		}
	}
	return ""
}

func (rec *record) ready(s *flowv1.ProjectProvisioningStep) bool {
	return !slices.ContainsFunc(s.GetDependsOn(), func(id string) bool {
		d, _ := rec.step(id)
		return d.GetState() != stepSucceeded
	})
}

func (rec *record) allSucceeded() bool {
	return !slices.ContainsFunc(rec.Run.m.GetSteps(), func(s *flowv1.ProjectProvisioningStep) bool { return s.GetState() != stepSucceeded })
}

// settleRun derives the state of the run from its steps.
func (rec *record) settleRun() { rec.settle(false) }

// settle is settleRun, which ends a run that succeeded only if settled is set.
func (rec *record) settle(settled bool) {
	run := rec.Run.m
	if final(run.GetState()) || run.GetState() == runCancelRequested {
		return
	}
	var waiting, active, failed, done bool
	reason := ""
	for _, s := range run.GetSteps() {
		switch s.GetState() {
		case stepWaiting:
			waiting = true
			reason = s.GetTitle() + ": " + s.GetError().GetMessage()
		case stepRunning, stepUnknown:
			active = true
		case stepPending:
			active = active || rec.ready(s)
		case stepRetryable:
			failed, done = true, true // it can still be repaired
		case stepPermanent:
			failed = true
		case stepSucceeded:
			done = true
		}
	}
	run.WaitingReason = ""
	switch {
	case rec.NoAuthority:
		run.State, run.WaitingReason = runWaiting, "You may not set up this project now. It goes on when you have the rights again."
	case waiting:
		run.State, run.WaitingReason = runWaiting, reason
	case active:
		run.State = runRunning
	case failed && done:
		run.State = runPartial
	case failed:
		run.State = runFailed
	case settled:
		run.State = runSucceeded
	default: // the last step is done, and the board still has to be enabled
		run.State = runRunning
	}
}

// outcome is what a call for a step brought.
type outcome struct {
	resources []*commonv1.ProvisionedResource
	projectID string
	outside   []*commonv1.RetainedResource
	grant     *combinev1.ForgeGrant
	// failure is set if resources were made, but not as asked.
	failure *Error
	// operation is an import that goes on.
	operation *combinev1.ImportOperation
}

func (e *Engine) execContext(r *domain.ProvisioningRun, step string) *commonv1.DelegatedExecutionContext {
	return &commonv1.DelegatedExecutionContext{ActorIssuer: r.ActorIssuer, ActorSubject: r.ActorSubject, TeamId: r.TeamID, PlanId: r.PlanID, RunId: r.ID, StepId: step}
}

// runStep sends one request for a step. That it is sent is recorded first, so
// that a crash leaves a step to reconcile with the same key.
func (e *Engine) runStep(ctx context.Context, r *domain.ProvisioningRun, id string) error {
	mismatch, failed := false, false
	rec, err := e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		s, priv := rec.step(id)
		if rec.Run.m.GetState() == runCancelRequested || !slices.Contains([]commonv1.ProvisioningStepState{stepPending, stepRunning, stepUnknown}, s.GetState()) {
			return errStepMoved
		}
		if s.GetState() == stepPending {
			s.Attempt++
			setStep(s, stepRunning, nil, e.now())
		}
		if priv.Operation == "" {
			req, _, err := e.request(rec, r, id)
			if refused := (*Error)(nil); errors.As(err, &refused) {
				e.failStep(s, priv, refused)
				rec.settleRun()
				failed = true
				return nil
			}
			if err != nil {
				return err
			}
			h, err := Fingerprint(req)
			if err != nil {
				return err
			}
			// The same key with another request would be refused, or worse.
			mismatch = priv.Hash != "" && priv.Hash != h
			priv.Hash = h
		}
		rec.settleRun()
		return nil
	})
	if errors.Is(err, errStepMoved) {
		return nil
	}
	if err != nil || failed {
		return err
	}
	var out *outcome
	if mismatch {
		err = Errorf(codeConflict, "the request of this step changed")
	} else {
		out, err = e.send(ctx, rec, r, id)
	}
	return e.finishStep(ctx, r, rec, id, out, err)
}

var errStepMoved = errors.New("the step changed")

// finishStep records what a call brought. sent is the record that it was made
// from.
func (e *Engine) finishStep(ctx context.Context, r *domain.ProvisioningRun, sent *record, id string, out *outcome, callErr error) error {
	_, was := sent.step(id)
	key, resume := was.Key, was.ResumeKey
	// The answer must be kept also when the daemon stops now.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := e.update(ctx, r.ID, func(_ *domain.ProvisioningRun, rec *record) error {
		s, priv := rec.step(id)
		if priv.Key != key || priv.ResumeKey != resume {
			return errNoChange // the person moved the step on meanwhile
		}
		if callErr != nil {
			e.failStep(s, priv, callErr)
		} else {
			e.applyOutcome(rec, s, priv, out)
		}
		rec.settleRun()
		return nil
	})
	return err
}

func (e *Engine) applyOutcome(rec *record, s *flowv1.ProjectProvisioningStep, priv *stepRecord, out *outcome) {
	now := e.now()
	for _, o := range out.outside {
		priv.Outside = append(priv.Outside, protoJSON[*commonv1.RetainedResource]{o})
	}
	if op := out.operation; op != nil {
		out.grant = op.GetForgeGrant()
		e.applyImport(s, priv, op)
	} else {
		s.Resources = out.resources
		state := stepSucceeded
		if out.failure != nil {
			state = stepPermanent
		}
		setStep(s, state, out.failure, now)
		priv.Tries, priv.NextAt = 0, time.Time{}
	}
	if g := out.grant; g.GetGrantId() != "" && g.GetGrantId() == rec.Choices.m.GetRepository().GetForgeGrantId() && g.GetRevision() > 0 {
		priv.Grant = &grantRecord{ID: g.GetGrantId(), Revision: g.GetRevision(), Upstream: cmp.Or(g.GetTarget().GetUpstreamName(), g.GetTarget().GetName()),
			Provider: g.GetTarget().GetProvider(), RepoID: g.GetTarget().GetForgeRepoId(), AccountID: g.GetAccountId(), AccountLogin: g.GetAccountLogin(),
			Visibility: visibilities[g.GetTarget().GetVisibility()]}
	}
	if out.projectID != "" {
		rec.Run.m.ProjectId = out.projectID
	}
}

// failStep classifies a call that didn't succeed.
func (e *Engine) failStep(s *flowv1.ProjectProvisioningStep, priv *stepRecord, err error) {
	now := e.now()
	again := func(state commonv1.ProvisioningStepState, shown *Error) {
		priv.Tries++
		priv.NextAt = now.Add(e.backoff(priv.Tries))
		if s.GetState() != state || !proto.Equal(s.GetError(), shown.Proto()) {
			setStep(s, state, shown, now)
		}
	}
	var refused *Error
	switch {
	case errors.Is(err, ErrUnsupported):
		setStep(s, stepPermanent, &Error{Code: codeUnavailable, Message: "This service is too old to set this up."}, now)
	case !errors.As(err, &refused):
		again(stepUnknown, Errorf(codeUnknown, "The service didn't answer. Checking whether it worked."))
	case refused.Code == codeUnknown:
		again(stepUnknown, refused)
	case refused.Code == codeInProgress:
		again(stepRunning, refused)
	case s.GetState() == stepUnknown && refused.Code == codeUnavailable:
		again(stepUnknown, Errorf(codeUnknown, "The service can't say yet whether it worked."))
	case refused.Code == codeUnavailable && priv.Tries < maxTries:
		again(stepRunning, refused)
	case refused.Code == codeConfirm, refused.Code == codeImportRef, refused.Code == codeAudience && priv.Audience != 0:
		priv.ResumeKey = ""
		setStep(s, stepWaiting, refused, now)
	case refused.Code == codeUnavailable, refused.Code == codeDenied:
		setStep(s, stepRetryable, refused, now)
	default:
		setStep(s, stepPermanent, refused, now)
	}
}

// applyImport shows the state of an import in its step.
func (e *Engine) applyImport(s *flowv1.ProjectProvisioningStep, priv *stepRecord, op *combinev1.ImportOperation) {
	now := e.now()
	priv.Operation, priv.Tries = op.GetOperationId(), 0
	priv.NextAt = now.Add(importPoll)
	failure := FromProto(op.GetError())
	switch op.GetState() {
	case combinev1.ImportState_IMPORT_STATE_PENDING, combinev1.ImportState_IMPORT_STATE_RUNNING:
		var percent *uint32
		if t := op.GetTotalBytes(); t > 0 {
			percent = proto.Uint32(uint32(min(100, max(0, op.GetReceivedBytes()*100/t))))
		}
		if s.GetState() != stepRunning || s.GetError() != nil || s.ProgressPercent == nil != (percent == nil) || s.GetProgressPercent() != ptrValue(percent) {
			s.ProgressPercent = percent
			setStep(s, stepRunning, nil, now)
		}
	case combinev1.ImportState_IMPORT_STATE_PUBLISHED:
		priv.ResumeKey, s.ProgressPercent = "", nil
		s.Resources = []*commonv1.ProvisionedResource{repoResource(op.GetRepo(), op.GetRevision(), now)}
		setStep(s, stepSucceeded, nil, now)
	case combinev1.ImportState_IMPORT_STATE_WAITING_FOR_CONFIRMATION:
		if failure == nil {
			failure = Errorf(codeConfirm, "The audience changed. Confirm who may see the repository.")
		}
		priv.ResumeKey = ""
		setStep(s, stepWaiting, failure, now)
	case combinev1.ImportState_IMPORT_STATE_FAILED, combinev1.ImportState_IMPORT_STATE_CANCELLED, combinev1.ImportState_IMPORT_STATE_EXPIRED:
		if failure == nil {
			failure = &Error{Code: codeConfirm, Message: "The import ended without a repository."}
		}
		priv.ResumeKey, s.ProgressPercent = "", nil
		state := stepRetryable
		switch {
		case failure.Code == codeLimit:
			state = stepPermanent
		case priv.ImportRef != "": // that reference is used up
			state = stepWaiting
		}
		setStep(s, state, failure, now)
	default:
		if s.GetState() != stepUnknown {
			setStep(s, stepUnknown, &Error{Code: codeUnknown, Message: "Combine is checking whether the import worked.", OperationID: op.GetOperationId()}, now)
		}
	}
}

func ptrValue(p *uint32) uint32 {
	if p == nil {
		return 0
	}
	return *p
}

func repoResource(repo *combinev1.Repo, revision int64, now time.Time) *commonv1.ProvisionedResource {
	return &commonv1.ProvisionedResource{Service: ServiceCombine, Kind: "repository", Id: repo.GetId(), Name: repo.GetName(), CreateRevision: revision, CreatedAt: timestamppb.New(now)}
}

// resourceOf returns the first resource of a step.
func (rec *record) resourceOf(id string) *commonv1.ProvisionedResource {
	s, _ := rec.step(id)
	if len(s.GetResources()) == 0 {
		return nil
	}
	return s.GetResources()[0]
}

// request builds the request of a step from the record alone, so that it is the
// same each time.
func (e *Engine) request(rec *record, r *domain.ProvisioningRun, id string) (req proto.Message, path string, err error) {
	c, run := rec.Choices.m, rec.Run.m
	_, priv := rec.step(id)
	ec := e.execContext(r, id)
	switch {
	case id == compProject:
		p := &hivev1.ProvisionProjectRequest{Context: ec, IdempotencyKey: priv.Key, Project: &hivev1.CreateProjectRequest{Name: c.GetSlug(), TeamId: c.GetTeamId()}}
		if h := c.GetChannel().GetHandle(); h != "" {
			p.SharkfinHandle = &h
		}
		return p, "/v1/provisioning/projects", nil
	case strings.HasPrefix(id, prefixRuntime):
		agent := strings.TrimPrefix(id, prefixRuntime)
		return &hivev1.ProvisionAgentRuntimeRequest{Context: ec, IdempotencyKey: priv.Key, AgentId: agent}, "/v1/provisioning/agents/" + pathID(agent) + "/runtime", nil
	case strings.HasPrefix(id, prefixAgent):
		i := slices.IndexFunc(c.GetAgents(), func(a *flowv1.AgentChoice) bool { return prefixAgent+a.GetAgentId() == id })
		if i < 0 {
			return nil, "", errors.New("the plan has no agent for step " + id)
		}
		a := c.GetAgents()[i]
		agent := &hivev1.CreateAgentRequest{Id: a.GetAgentId(), Name: a.GetName(), TeamId: c.GetTeamId()}
		if i > 0 {
			agent.LeadId = c.GetAgents()[0].GetAgentId()
		}
		return &hivev1.ProvisionAgentRequest{
			Context: ec, IdempotencyKey: priv.Key, Agent: agent, ProjectId: run.GetProjectId(),
			Roles: []*hivev1.AgentRoleAssignment{{RoleId: a.GetRoleId()}}, CanHoldProjectHandle: i == 0 && c.GetChannel().GetHandle() != "",
			IsProjectLead: a.GetIsProjectLead(),
		}, "/v1/provisioning/agents", nil
	case id == compRepository:
		return repoRequest(c.GetRepository(), c, run, priv, ec)
	case id == compChannel:
		return &sharkfinv1.ProvisionChannelRequest{
			Context: ec, IdempotencyKey: priv.Key, ExpectedAudienceDigest: priv.Digest,
			Channel: &sharkfinv1.CreateChannelRequest{Name: c.GetChannel().GetName(), AudienceMode: channelModes[priv.Audience], Members: priv.Members, ProjectId: run.GetProjectId()},
		}, "/api/v1/provisioning/channels", nil
	case id == compFlowProject:
		return &flowv1.ProvisionFlowProjectRequest{Context: ec, IdempotencyKey: priv.Key, HiveProjectId: run.GetProjectId(), Project: &flowv1.CreateFlowProjectRequest{
			Name: c.GetSlug(), Description: c.GetDescription(), ChannelName: c.GetChannel().GetName(), ChannelAlreadyExists: true,
		}}, "", nil
	case id == compBoard:
		repo := c.GetRepository()
		b := &flowv1.ProvisionWorkflowInstanceRequest{
			Context: ec, IdempotencyKey: priv.Key, HiveProjectId: run.GetProjectId(), MergePolicy: repo.GetMergePolicy(),
			Instance: &flowv1.CreateWorkflowInstanceRequest{TemplateId: c.GetBoard().GetTemplateId(), TeamId: c.GetTeamId(), ProjectId: rec.resourceOf(compFlowProject).GetId(), Name: c.GetBoard().GetName()},
		}
		if repo != nil {
			_, made := rec.step(compRepository)
			if err := boardRepository(b, repo, rec.resourceOf(compRepository).GetName(), made.Grant); err != nil {
				return nil, "", err
			}
		}
		if agents := c.GetAgents(); len(agents) > 0 {
			// Whom Flow wakes at a gate. It gives no rights of a project Lead.
			b.Instance.Lead = agents[max(0, slices.IndexFunc(agents, (*flowv1.AgentChoice).GetIsProjectLead))].GetAgentId()
		}
		return b, "", nil
	}
	return nil, "", errors.New("unknown step " + id)
}

// boardRepository connects the board to its repository. It can publish only with
// the grant that Combine bound to the repository: without one, publishing is off.
func boardRepository(b *flowv1.ProvisionWorkflowInstanceRequest, repo *flowv1.RepositoryChoice, name string, grant *grantRecord) error {
	target, err := boardTarget(repo, grant)
	if err != nil {
		return err
	}
	b.PublicationPolicy = &flowv1.PublicationPolicy{ApprovalMode: repo.GetPublicationApprovalMode(), Target: target}
	if target != nil && grant != nil {
		b.PublicationPolicy.PublishGrantId, b.PublicationPolicy.PublishGrantRevision = grant.ID, grant.Revision
	}
	add := func(adapter string, config map[string]any) error {
		cfg, err := structpb.NewStruct(config)
		b.Instance.IntegrationConfigs = append(b.Instance.IntegrationConfigs, &flowv1.IntegrationConfig{AdapterType: adapter, Config: cfg})
		return err
	}
	base := target.GetUpstreamBaseRef()
	combine := map[string]any{"repo": name}
	if base != "" {
		combine["default_base"] = base
	}
	if err := add("combine", combine); err != nil {
		return err
	}
	if target.GetProvider() != "github" || grant == nil || grant.Upstream == "" {
		return nil
	}
	// The events tell what became of the pull requests.
	return add("github", map[string]any{"repo": grant.Upstream, "default_base": base, "events": true})
}

var visibilities = map[combinev1.RepoVisibility]string{
	combinev1.RepoVisibility_REPO_VISIBILITY_PRIVATE:  "private",
	combinev1.RepoVisibility_REPO_VISIBILITY_INTERNAL: "internal",
	combinev1.RepoVisibility_REPO_VISIBILITY_PUBLIC:   "public",
}

// boardTarget is where the board may publish. A repository that the run created
// on the forge got its ID only then: Combine says it with the bound grant.
func boardTarget(repo *flowv1.RepositoryChoice, grant *grantRecord) (*flowv1.PublicationTarget, error) {
	t := repo.GetPublicationTarget()
	if t == nil || repo.GetEmpty().GetUpstream() == "" {
		return t, nil
	}
	if grant == nil || grant.RepoID == "" {
		return nil, Errorf(codeInvalid, "Combine doesn't say which repository it created on the forge, so the board can't publish to it")
	}
	t = proto.CloneOf(t)
	t.Provider, t.UpstreamRepoId, t.UpstreamName = grant.Provider, grant.RepoID, repo.GetEmpty().GetUpstream()
	t.PublishingAccountId, t.PublishingAccountLogin, t.Visibility = grant.AccountID, grant.AccountLogin, grant.Visibility
	return t, nil
}

func repoRequest(repo *flowv1.RepositoryChoice, c *flowv1.ProjectChoices, run *flowv1.ProjectProvisioningRun, priv *stepRecord, ec *commonv1.DelegatedExecutionContext) (proto.Message, string, error) {
	if repo.GetPublicUrl() == "" && priv.ImportRef == "" {
		return &combinev1.ProvisionRepoRequest{
			Context: ec, IdempotencyKey: priv.Key, ProjectId: run.GetProjectId(), MergePolicy: repo.GetMergePolicy(), RequestedAudience: priv.Audience,
			ExpectedAudienceDigest: priv.Digest, ForgeGrantId: repo.GetForgeGrantId(),
			Repo: &combinev1.CreateRepoRequest{Name: repo.GetName(), Description: c.GetDescription(), Private: priv.Audience == scopeTeam, Upstream: repo.GetEmpty().GetUpstream()},
		}, "/api/v1/provisioning/repos", nil
	}
	req := &combinev1.StartImportRequest{
		Context: ec, IdempotencyKey: priv.Key, Name: repo.GetName(), Description: c.GetDescription(), ProjectId: run.GetProjectId(), MergePolicy: repo.GetMergePolicy(),
		Contribution: contribution(repo.GetPublicationTarget()), RequestedAudience: priv.Audience, ExpectedAudienceDigest: priv.Digest, ForgeGrantId: repo.GetForgeGrantId(),
	}
	if priv.ImportRef != "" {
		req.Source = &combinev1.StartImportRequest_ImportRef{ImportRef: priv.ImportRef}
	} else {
		req.Source = &combinev1.StartImportRequest_PublicUrl{PublicUrl: repo.GetPublicUrl()}
	}
	return req, "/api/v1/provisioning/imports", nil
}

// send makes the call that a step needs now.
func (e *Engine) send(ctx context.Context, rec *record, r *domain.ProvisioningRun, id string) (*outcome, error) {
	_, priv := rec.step(id)
	now := e.now()
	if priv.Operation != "" {
		if priv.ResumeKey == "" {
			op, err := e.importStatus(ctx, r, id, priv.Operation)
			return &outcome{operation: op}, err
		}
		var resp combinev1.ResumeImportResponse
		err := e.services.Call(ctx, ServiceCombine, "/api/v1/provisioning/imports/"+pathID(priv.Operation)+"/resume", &combinev1.ResumeImportRequest{
			Context: e.execContext(r, id), IdempotencyKey: priv.ResumeKey, OperationId: priv.Operation, RequestedAudience: priv.Audience, ExpectedAudienceDigest: priv.Digest,
		}, &resp)
		return importOutcome(resp.GetOperation(), err)
	}
	req, path, err := e.request(rec, r, id)
	if err != nil {
		return nil, err
	}
	resource := func(service, kind, id, name string, revision int64) (*outcome, error) {
		if id == "" {
			return nil, ErrNoAnswer // an answer without the ID says nothing
		}
		return &outcome{resources: []*commonv1.ProvisionedResource{{Service: service, Kind: kind, Id: id, Name: name, CreateRevision: revision, CreatedAt: timestamppb.New(now)}}}, nil
	}
	switch m := req.(type) {
	case *hivev1.ProvisionProjectRequest:
		var resp hivev1.ProvisionProjectResponse
		if err := e.services.Call(ctx, ServiceHive, path, m, &resp); err != nil {
			return nil, err
		}
		out, err := resource(ServiceHive, "project", resp.GetProject().GetId(), resp.GetProject().GetName(), resp.GetRevision())
		if err == nil {
			out.projectID = resp.GetProject().GetId()
		}
		return out, err
	case *hivev1.ProvisionAgentRequest:
		var resp hivev1.ProvisionAgentResponse
		if err := e.services.Call(ctx, ServiceHive, path, m, &resp); err != nil {
			return nil, err
		}
		out, err := resource(ServiceHive, "agent", resp.GetAgent().GetId(), resp.GetAgent().GetName(), resp.GetRevision())
		if err == nil && m.GetIsProjectLead() && !resp.GetProjectLeadAssigned() {
			// An older Hive made an ordinary agent. It is kept for the cleanup.
			out.failure = Errorf(codeUnavailable, "Hive did not assign the project Lead.")
		}
		// In a replay the answer is about the creation. It says nothing about who is
		// a Lead now, so it isn't recorded.
		return out, err
	case *hivev1.ProvisionAgentRuntimeRequest:
		var resp hivev1.ProvisionAgentRuntimeResponse
		if err := e.services.Call(ctx, ServiceHive, path, m, &resp); err != nil {
			return nil, err
		}
		out := &outcome{}
		for _, d := range resp.GetDrives() {
			out.resources = append(out.resources, &commonv1.ProvisionedResource{Service: "nexus", Kind: "drive", Id: d.GetDriveId(), Name: d.GetRole(), CreateRevision: d.GetCreateRevision(), CreatedAt: timestamppb.New(now)})
		}
		return out, nil
	case *combinev1.ProvisionRepoRequest:
		var resp combinev1.ProvisionRepoResponse
		if err := e.services.Call(ctx, ServiceCombine, path, m, &resp); err != nil {
			return nil, err
		}
		out, err := resource(ServiceCombine, "repository", resp.GetRepo().GetId(), resp.GetRepo().GetName(), resp.GetRevision())
		if err == nil {
			out.outside, out.grant = resp.GetRetained(), resp.GetForgeGrant()
		}
		return out, err
	case *combinev1.StartImportRequest:
		var resp combinev1.StartImportResponse
		err := e.services.Call(ctx, ServiceCombine, path, m, &resp)
		return importOutcome(resp.GetOperation(), err)
	case *sharkfinv1.ProvisionChannelRequest:
		var resp sharkfinv1.ProvisionChannelResponse
		if err := e.services.Call(ctx, ServiceSharkfin, path, m, &resp); err != nil {
			return nil, err
		}
		return resource(ServiceSharkfin, "channel", resp.GetChannel().GetUuid(), resp.GetChannel().GetName(), resp.GetRevision())
	case *flowv1.ProvisionFlowProjectRequest:
		resp, _, err := e.flow.ProvisionProject(ctx, SelfCaller, m)
		if err != nil {
			return nil, err
		}
		return resource(ServiceFlow, "project", resp.GetProject().GetId(), resp.GetProject().GetName(), resp.GetRevision())
	case *flowv1.ProvisionWorkflowInstanceRequest:
		resp, _, err := e.flow.ProvisionInstance(ctx, SelfCaller, m)
		if err != nil {
			return nil, err
		}
		return resource(ServiceFlow, "board", resp.GetInstance().GetId(), resp.GetInstance().GetName(), resp.GetRevision())
	}
	return nil, errors.New("no call for step " + id)
}

func importOutcome(op *combinev1.ImportOperation, err error) (*outcome, error) {
	if err != nil {
		return nil, err
	}
	if op.GetOperationId() == "" || op.GetState() == combinev1.ImportState_IMPORT_STATE_PUBLISHED && op.GetRepo().GetId() == "" {
		return nil, ErrNoAnswer
	}
	return &outcome{operation: op}, nil
}

func (e *Engine) importStatus(ctx context.Context, r *domain.ProvisioningRun, step, operation string) (*combinev1.ImportOperation, error) {
	var resp combinev1.GetImportResponse
	err := e.services.Call(ctx, ServiceCombine, "/api/v1/provisioning/imports/"+pathID(operation)+"/status", &combinev1.GetImportRequest{Context: e.execContext(r, step), OperationId: operation}, &resp)
	out, err := importOutcome(resp.GetOperation(), err)
	if err != nil {
		return nil, err
	}
	return out.operation, nil
}

func (e *Engine) recordAudit(ctx context.Context, typ domain.AuditEventType, payload map[string]string, who string) {
	raw, err := json.Marshal(payload)
	if err == nil {
		err = e.store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: typ, AgentID: who, Payload: raw})
	}
	if err != nil {
		log.Warn("record provisioning audit event", "type", typ, "err", err)
	}
}
