// SPDX-License-Identifier: Apache-2.0
package provisioning

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"

	combinev1 "github.com/Work-Fort/Proto/gen/go/workfort/combine/v1"
	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	hivev1 "github.com/Work-Fort/Proto/gen/go/workfort/hive/v1"
	sharkfinv1 "github.com/Work-Fort/Proto/gen/go/workfort/sharkfin/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Proto/wire"
)

// Component and step IDs. The agent ones have the agent's ID behind them.
const (
	compProject     = "project"
	compRepository  = "repository"
	compChannel     = "channel"
	compFlowProject = "flow-project"
	compBoard       = "board"
	prefixAgent     = "agent-"
	prefixRuntime   = "runtime-"
)

const (
	scopeMembers = commonv1.AudienceScope_AUDIENCE_SCOPE_MEMBERS
	scopeTeam    = commonv1.AudienceScope_AUDIENCE_SCOPE_TEAM
	scopeFort    = commonv1.AudienceScope_AUDIENCE_SCOPE_FORT
	scopePublic  = commonv1.AudienceScope_AUDIENCE_SCOPE_PUBLIC

	available   = flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_AVAILABLE
	unavailable = flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNAVAILABLE
	unsupported = flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNSUPPORTED
	blocked     = flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_BLOCKED
)

var slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?$`)

func reason(code, field, message string) *commonv1.BlockedReason {
	return &commonv1.BlockedReason{Code: code, Field: field, Message: message}
}

// checkChoices returns what is wrong with c without asking anybody.
func checkChoices(c *flowv1.ProjectChoices) []*commonv1.BlockedReason {
	var out []*commonv1.BlockedReason
	add := func(field, message string) { out = append(out, reason("invalid", field, message)) }
	if !slugPattern.MatchString(c.GetSlug()) {
		add("slug", "Use 1 to 64 lowercase letters, digits and inner hyphens.")
	}
	if r := c.GetRepository(); r != nil {
		if strings.TrimSpace(r.GetName()) == "" {
			add("repository.name", "The repository needs a name.")
		}
		switch src := r.GetSource().(type) {
		case *flowv1.RepositoryChoice_Empty:
			if src.Empty.GetUpstream() != "" && r.GetForgeGrantId() == "" {
				add("repository.forge_grant_id", "Creating a repository on the forge needs a grant.")
			}
		case *flowv1.RepositoryChoice_PublicUrl:
			if u, err := url.Parse(src.PublicUrl); err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
				add("repository.public_url", "Use an HTTPS address without credentials.")
			}
		case *flowv1.RepositoryChoice_ImportRef:
			if src.ImportRef == "" {
				add("repository.import_ref", "The reference is empty.")
			}
		default:
			add("repository.source", "Choose where the content comes from.")
		}
		switch r.GetMergePolicy() {
		case commonv1.MergePolicy_MERGE_POLICY_LEAD_APPROVES, commonv1.MergePolicy_MERGE_POLICY_HUMAN_ONLY, commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY:
		default:
			add("repository.merge_policy", "Choose who may merge.")
		}
		switch r.GetPublicationApprovalMode() {
		case flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_UNSPECIFIED, flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE,
			flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED:
		default:
			add("repository.publication_approval_mode", "This approval mode is not known.")
		}
		if t := r.GetPublicationTarget(); t != nil {
			if r.GetForgeGrantId() == "" {
				add("repository.forge_grant_id", "Publishing needs a grant.")
			}
			created := r.GetEmpty().GetUpstream() != ""
			if t.GetProvider() == "" || t.GetUpstreamBaseRef() == "" || created == (t.GetUpstreamRepoId() != "") || created && t.GetForkRepoId() != "" {
				add("repository.publication_target", "The target needs the forge, the branch and the ID of the repository. A repository that this setup creates has no ID yet, and no fork.")
			}
			if t.GetForkRepoId() != "" && r.GetMergePolicy() != commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY {
				add("repository.merge_policy", "With a fork, only the maintainers of the upstream merge.")
			}
		} else if r.GetPublicationApprovalMode() == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED {
			add("repository.publication_target", "Standing consent needs a target.")
		}
	}
	if ch := c.GetChannel(); ch != nil {
		if strings.TrimSpace(ch.GetName()) == "" {
			add("channel.name", "The channel needs a name.")
		}
		if len(ch.GetMembers()) > 0 && ch.GetAudience() != scopeMembers {
			add("channel.members", "Members can only be named for a channel for members.")
		}
	}
	if b := c.GetBoard(); b != nil && (b.GetTemplateId() == "" || strings.TrimSpace(b.GetName()) == "") {
		add("board", "The board needs a name and a template.")
	}
	seen := map[string]bool{}
	for _, a := range c.GetAgents() {
		if a.GetAgentId() == "" || a.GetName() == "" || a.GetRoleId() == "" || seen[a.GetAgentId()] {
			add("agents", "Each agent needs its own ID, a name and a role.")
		}
		seen[a.GetAgentId()] = true
		if a.GetRuntime() != nil {
			// Hive's contract has no field for it. Nothing is dropped in silence.
			out = append(out, reason("runtime_unsupported", "agents.runtime", "Hive can't take a runtime for one agent yet. Leave it out to use the default of the team."))
		}
	}
	return out
}

// preview is what the services say about the choices now.
type preview struct {
	components []*flowv1.ComponentPlan
	audience   *commonv1.EffectiveAudience
	blocked    []*commonv1.BlockedReason
	// hash covers the digests of all audiences.
	hash string
	// asked is false if a service had no answer, so that nothing can be compared.
	asked bool
}

func (p *preview) canStart() bool {
	return len(p.blocked) == 0 && !slices.ContainsFunc(p.components, func(c *flowv1.ComponentPlan) bool { return c.GetAvailability() != available })
}

// asks calls a preview route and settles the availability of c.
func (e *Engine) asks(ctx context.Context, p *preview, c *flowv1.ComponentPlan, path string, req, resp proto.Message) bool {
	err := e.services.Call(ctx, c.GetService(), path, req, resp)
	var refused *Error
	switch {
	case err == nil:
		return true
	case errors.Is(err, ErrUnsupported):
		c.Availability = unsupported
	case errors.As(err, &refused) && refused.Code != codeUnavailable:
		c.Availability = blocked
		c.BlockedReasons = append(c.BlockedReasons, reason("refused", "", refused.Message))
	default:
		p.asked = false
		c.Availability = unavailable
	}
	return false
}

func settle(c *flowv1.ComponentPlan) {
	if c.Availability == flowv1.ComponentAvailability_COMPONENT_AVAILABILITY_UNSPECIFIED {
		c.Availability = available
	}
	if c.Availability != unsupported && (len(c.GetBlockedReasons()) > 0 || len(c.GetConflicts()) > 0) {
		c.Availability = blocked
	}
}

func agentIDs(c *flowv1.ProjectChoices) []string {
	var out []string
	for _, a := range c.GetAgents() {
		out = append(out, a.GetAgentId())
	}
	return out
}

func previewContext(who Person, team string) *commonv1.DelegatedPreviewContext {
	return &commonv1.DelegatedPreviewContext{ActorIssuer: who.Issuer, ActorSubject: who.Subject, TeamId: team}
}

// repoPreview asks Combine about the repository of c for one audience.
func (e *Engine) repoPreview(ctx context.Context, p *preview, comp *flowv1.ComponentPlan, who Person, c *flowv1.ProjectChoices, scope commonv1.AudienceScope, importRef, projectID string, planned []string) {
	r := c.GetRepository()
	switch scope {
	case scopeTeam, scopeFort, scopePublic:
	case scopeMembers:
		comp.BlockedReasons = append(comp.BlockedReasons, reason("isolation_unsupported", "repository.audience", "A repository can't be limited to named members. Choose the team."))
		return
	default:
		comp.BlockedReasons = append(comp.BlockedReasons, reason("invalid", "repository.audience", "Choose who can see the repository."))
		return
	}
	req := &combinev1.PreviewRepoProvisioningRequest{
		Context: previewContext(who, c.GetTeamId()), Name: r.GetName(), RequestedAudience: scope, MergePolicy: r.GetMergePolicy(),
		ForgeGrantId: r.GetForgeGrantId(), PlannedAgentIds: planned, ProjectId: projectID, Contribution: contribution(r.GetPublicationTarget()),
	}
	switch {
	case importRef != "":
		req.Source = &combinev1.PreviewRepoProvisioningRequest_ImportRef{ImportRef: importRef}
	case r.GetPublicUrl() != "":
		req.Source = &combinev1.PreviewRepoProvisioningRequest_PublicUrl{PublicUrl: r.GetPublicUrl()}
	}
	var resp combinev1.PreviewRepoProvisioningResponse
	if !e.asks(ctx, p, comp, "/api/v1/provisioning/preview", req, &resp) {
		return
	}
	comp.Audience, comp.CanPublish = resp.GetAudience(), resp.GetCanPublish()
	comp.BlockedReasons = append(comp.BlockedReasons, resp.GetBlockedReasons()...)
	if !resp.GetNameAvailable() && projectID == "" {
		comp.Conflicts = append(comp.Conflicts, reason("name_taken", "repository.name", "The name is taken."))
	}
	checkAudience(comp, scope)
}

// checkAudience blocks c unless the service answered for the scope that was
// asked, with a digest that can be confirmed.
func checkAudience(c *flowv1.ComponentPlan, scope commonv1.AudienceScope) {
	if len(c.GetBlockedReasons()) == 0 && (c.GetAudience().GetDigest() == "" || c.GetAudience().GetScope() != scope) {
		c.BlockedReasons = append(c.BlockedReasons, reason("isolation_unsupported", c.GetKind()+".audience", "The service doesn't confirm this audience."))
	}
}

func contribution(t *flowv1.PublicationTarget) *combinev1.RepoContribution {
	if t.GetForkRepoId() == "" {
		return nil
	}
	return &combinev1.RepoContribution{Provider: t.GetProvider(), UpstreamRepoId: t.GetUpstreamRepoId(), ForkRepoId: t.GetForkRepoId(), UpstreamBaseRef: t.GetUpstreamBaseRef()}
}

var channelModes = map[commonv1.AudienceScope]sharkfinv1.ChannelAudienceMode{
	scopeMembers: sharkfinv1.ChannelAudienceMode_CHANNEL_AUDIENCE_MODE_MEMBERS,
	scopeTeam:    sharkfinv1.ChannelAudienceMode_CHANNEL_AUDIENCE_MODE_TEAM,
	scopeFort:    sharkfinv1.ChannelAudienceMode_CHANNEL_AUDIENCE_MODE_FORT,
}

func (e *Engine) channelPreview(ctx context.Context, p *preview, comp *flowv1.ComponentPlan, who Person, c *flowv1.ProjectChoices, scope commonv1.AudienceScope, members, planned []string, again bool) {
	mode, ok := channelModes[scope]
	if !ok {
		comp.BlockedReasons = append(comp.BlockedReasons, reason("isolation_unsupported", "channel.audience", "A channel is for its members, the team or the fort."))
		return
	}
	var resp sharkfinv1.PreviewChannelProvisioningResponse
	if !e.asks(ctx, p, comp, "/api/v1/provisioning/channels/preview", &sharkfinv1.PreviewChannelProvisioningRequest{
		Context: previewContext(who, c.GetTeamId()), Name: c.GetChannel().GetName(), AudienceMode: mode, Members: members, PlannedAgentIds: planned,
	}, &resp) {
		return
	}
	comp.Audience = resp.GetAudience()
	comp.BlockedReasons = append(comp.BlockedReasons, resp.GetBlockedReasons()...)
	if !resp.GetNameAvailable() && !again {
		comp.Conflicts = append(comp.Conflicts, reason("name_taken", "channel.name", "The name is taken."))
	}
	checkAudience(comp, scope)
}

func hivePreview(who Person, c *flowv1.ProjectChoices) *hivev1.PreviewProjectProvisioningRequest {
	req := &hivev1.PreviewProjectProvisioningRequest{
		Context: previewContext(who, c.GetTeamId()), ProjectName: c.GetSlug(), SharkfinHandle: c.GetChannel().GetHandle(), RequestedAudience: scopeTeam,
	}
	for _, a := range c.GetAgents() {
		req.Agents = append(req.Agents, &hivev1.PlannedAgent{AgentId: a.GetAgentId(), Name: a.GetName(), RoleId: a.GetRoleId(), IsProjectLead: a.GetIsProjectLead()})
	}
	return req
}

// preview asks every service about c for who. Nothing is created.
func (e *Engine) preview(ctx context.Context, who Person, c *flowv1.ProjectChoices) *preview {
	p := &preview{asked: true, blocked: checkChoices(c)}
	add := func(id, service, kind, name string, deps ...string) *flowv1.ComponentPlan {
		comp := &flowv1.ComponentPlan{ComponentId: id, Service: service, Kind: kind, Name: name, DependsOn: deps}
		p.components = append(p.components, comp)
		return comp
	}
	ids := agentIDs(c)

	project := add(compProject, ServiceHive, "project", c.GetSlug())
	req := hivePreview(who, c)
	var hive hivev1.PreviewProjectProvisioningResponse
	hiveOK := e.asks(ctx, p, project, "/v1/provisioning/preview", req, &hive)
	if hiveOK {
		project.Audience = hive.GetAudience()
		project.Conflicts, project.BlockedReasons = hive.GetConflicts(), hive.GetBlockedReasons()
		checkAudience(project, scopeTeam)
	}
	created := []string{compProject}
	for i, a := range c.GetAgents() {
		deps := []string{compProject}
		if i > 0 { // the first one leads the others
			deps = append(deps, prefixAgent+ids[0])
		}
		agent := add(prefixAgent+a.GetAgentId(), ServiceHive, "agent", a.GetName(), deps...)
		created = append(created, agent.GetComponentId())
		runtime := add(prefixRuntime+a.GetAgentId(), ServiceHive, "agent_runtime", a.GetName(), agent.GetComponentId())
		if !hiveOK {
			agent.Availability, runtime.Availability = project.Availability, project.Availability
			continue
		}
		i := slices.IndexFunc(hive.GetAgents(), func(r *hivev1.PlannedAgentReadiness) bool { return r.GetAgentId() == a.GetAgentId() })
		if i < 0 || !hive.GetAgents()[i].GetReady() {
			if i >= 0 {
				agent.BlockedReasons = hive.GetAgents()[i].GetBlockedReasons()
			}
			if len(agent.GetBlockedReasons()) == 0 {
				agent.BlockedReasons = append(agent.BlockedReasons, reason("not_ready", "agents", "Hive says that this agent can't be set up."))
			}
		}
		if a.GetIsProjectLead() && !hive.GetProjectLeadAssignmentSupported() {
			agent.Availability = unsupported
			agent.BlockedReasons = append(agent.BlockedReasons, reason("project_lead_unsupported", "agents.is_project_lead", leadsUnsupported))
		}
	}
	if r := c.GetRepository(); r != nil {
		e.repoPreview(ctx, p, add(compRepository, ServiceCombine, "repository", r.GetName(), created...), who, c, r.GetAudience(), r.GetImportRef(), "", ids)
	}
	if ch := c.GetChannel(); ch != nil {
		e.channelPreview(ctx, p, add(compChannel, ServiceSharkfin, "channel", ch.GetName(), created...), who, c, ch.GetAudience(), ch.GetMembers(), ids, false)
	}
	if b := c.GetBoard(); b != nil {
		add(compFlowProject, ServiceFlow, "project", c.GetSlug(), compProject)
		deps := []string{compFlowProject}
		if c.GetRepository() != nil {
			deps = append(deps, compRepository)
		}
		board := add(compBoard, ServiceFlow, "board", b.GetName(), deps...)
		if err := e.checkBoard(ctx, b.GetTemplateId()); err != nil {
			board.BlockedReasons = append(board.BlockedReasons, reason("template_unavailable", "board.template_id", "This workflow template can't be used."))
		}
	}
	var parts [][]byte
	for _, comp := range p.components {
		settle(comp)
		if a := comp.GetAudience(); a != nil {
			parts = append(parts, []byte(comp.GetComponentId()), []byte(a.GetDigest()))
			if p.audience == nil || a.GetScope() > p.audience.GetScope() {
				p.audience = a
			}
		}
	}
	p.hash = digest(parts...)
	return p
}

// Plan previews the choices of who and stores the plan to confirm.
func (e *Engine) Plan(ctx context.Context, who Person, req *flowv1.PlanProjectRequest) (*flowv1.PlanProjectResponse, error) {
	c := proto.Clone(req.GetChoices()).(*flowv1.ProjectChoices)
	if c.GetTeamId() == "" {
		return nil, Errorf(codeContext, "choose a team that exists")
	}
	if err := e.authorize(ctx, who, c.GetTeamId()); err != nil {
		return nil, err
	}
	if r := c.GetRepository(); r != nil && r.GetPublicationApprovalMode() == flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_UNSPECIFIED {
		r.PublicationApprovalMode = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE
	}
	p := e.preview(ctx, who, c)
	resp := &flowv1.PlanProjectResponse{
		PlanId: e.newID("plan"), ExpiresAt: timestamppb.New(e.now().Add(planTTL)), Choices: c, Audience: p.audience,
		Components: p.components, CanStart: p.canStart(), BlockedReasons: p.blocked,
	}
	choices, err := Fingerprint(c)
	if err != nil {
		return nil, err
	}
	raw, err := wire.Marshal(resp)
	if err != nil {
		return nil, err
	}
	return resp, e.store.CreateProvisioningPlan(ctx, &domain.ProvisioningPlan{
		ID: resp.GetPlanId(), ActorIssuer: who.Issuer, ActorSubject: who.Subject, TeamID: c.GetTeamId(),
		ChoicesHash: choices, AudienceHash: p.hash, ExpiresAt: resp.GetExpiresAt().AsTime(), Plan: string(raw),
	})
}
