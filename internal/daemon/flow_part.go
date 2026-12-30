// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	commonv1 "github.com/Work-Fort/Proto/gen/go/workfort/common/v1"
	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"
	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/provisioning"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// Operations of the replay key. Stored: never rename them.
const (
	opProvisionProject  = "provision_project"
	opProvisionInstance = "provision_instance"
	opDeleteProject     = "delete_project"
	opDeleteInstance    = "delete_instance"
)

// flowPart implements provisioning.FlowPart on Flow's own store.
type flowPart struct {
	store domain.Store
	svc   *workflow.Service
	authz *AuthzService
}

var _ provisioning.FlowPart = (*flowPart)(nil)

// NewFlowPart returns Flow's own part of a provisioning run.
func NewFlowPart(store domain.Store, svc *workflow.Service, authz *AuthzService) provisioning.FlowPart {
	return &flowPart{store: store, svc: svc, authz: authz}
}

// checkExecution refuses an incomplete context or key.
func checkExecution(c *commonv1.DelegatedExecutionContext, keys ...string) error {
	for _, v := range []string{c.GetActorIssuer(), c.GetActorSubject(), c.GetTeamId(), c.GetPlanId(), c.GetRunId(), c.GetStepId()} {
		if strings.TrimSpace(v) == "" {
			return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "the execution context is not complete")
		}
	}
	for _, k := range keys {
		if !provisioning.ValidKey(k) {
			return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_INVALID_CONTEXT, "an idempotency key is required, with at most %d characters", provisioning.MaxKeyLength)
		}
	}
	return nil
}

func replayKey(caller string, c *commonv1.DelegatedExecutionContext, operation, key string) domain.ProvisioningKey {
	return domain.ProvisioningKey{Caller: caller, ActorIssuer: c.GetActorIssuer(), ActorSubject: c.GetActorSubject(),
		TeamID: c.GetTeamId(), Operation: operation, Key: key}
}

// provisionedErr turns a refusal of the store into one of the shared codes.
func provisionedErr(err error) error {
	switch {
	case errors.Is(err, domain.ErrProvisioningKeyUsed):
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_IDEMPOTENCY_CONFLICT, "the idempotency key was used for a different request")
	case errors.Is(err, domain.ErrAlreadyExists):
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_NAME_TAKEN, "the name or key is taken")
	case errors.Is(err, domain.ErrProvisionedChanged):
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_CHANGED, "the resource changed, or another call created it")
	case errors.Is(err, domain.ErrProvisionedUsed):
		return provisioning.Errorf(commonv1.ProvisioningErrorCode_PROVISIONING_ERROR_CODE_RESOURCE_IN_USE, "the resource is or was used")
	}
	return err
}

// invalidInput is err as a refusal of the request's content.
func invalidInput(err error) error {
	var status huma.StatusError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &status) && status.GetStatus() == 403, errors.Is(err, domain.ErrPermissionDenied):
		return delegationDenied()
	case errors.As(err, &status) && status.GetStatus() >= 500:
		return err
	}
	return fmt.Errorf("%w: %w", domain.ErrValidation, err)
}

// toREST and fromREST copy between a message and the JSON type of the REST API, which have
// the same wire form.
func toREST(m proto.Message, dst any) error {
	raw, err := wire.Marshal(m)
	if err == nil {
		err = json.Unmarshal(raw, dst)
	}
	return err
}

func fromREST(src any, m proto.Message) error {
	raw, err := json.Marshal(src)
	if err == nil {
		err = wire.Unmarshal(raw, m)
	}
	return err
}

// replayed fills resp from the original call, if there is one.
func (f *flowPart) replayed(ctx context.Context, key domain.ProvisioningKey, hash string, resp proto.Message) (bool, error) {
	op, err := f.store.GetProvisioningOperation(ctx, key)
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return false, nil
	case err != nil:
		return false, err
	case op.RequestHash != hash:
		return false, provisionedErr(domain.ErrProvisioningKeyUsed)
	}
	return true, wire.Unmarshal([]byte(op.Response), resp)
}

func respondWith(resp proto.Message, fill func() error) func() (string, error) {
	return func() (string, error) {
		if err := fill(); err != nil {
			return "", err
		}
		raw, err := wire.Marshal(resp)
		return string(raw), err
	}
}

func (f *flowPart) ProvisionProject(ctx context.Context, caller string, req *flowv1.ProvisionFlowProjectRequest) (*flowv1.ProvisionFlowProjectResponse, bool, error) {
	c := req.GetContext()
	if err := checkExecution(c, req.GetIdempotencyKey()); err != nil {
		return nil, false, err
	}
	norm := proto.CloneOf(req)
	norm.IdempotencyKey = ""
	hash, err := provisioning.Fingerprint(norm)
	if err != nil {
		return nil, false, err
	}
	key := replayKey(caller, c, opProvisionProject, req.GetIdempotencyKey())
	resp := &flowv1.ProvisionFlowProjectResponse{}
	if done, err := f.replayed(ctx, key, hash, resp); done || err != nil {
		return resp, false, err
	}

	in := req.GetProject()
	if req.GetHiveProjectId() == "" || strings.TrimSpace(in.GetName()) == "" || strings.TrimSpace(in.GetChannelName()) == "" {
		return nil, false, fmt.Errorf("%w: hive_project_id, project.name and project.channel_name are required", domain.ErrValidation)
	}
	if err := errors.Join(checkProjectName(in.GetName()), validKeyOrEmpty(in.GetKey())); err != nil {
		return nil, false, invalidInput(err)
	}
	vocabulary := vocabularyIDOf(ctx, f.store, in.GetVocabularyId())
	if vocabulary == "" {
		v, err := f.store.GetVocabularyByName(ctx, "sdlc")
		if err != nil {
			return nil, false, fmt.Errorf("default vocabulary: %w", err)
		}
		vocabulary = v.ID
	} else if _, err := f.store.GetVocabulary(ctx, vocabulary); err != nil {
		return nil, false, invalidInput(err)
	}
	p := &domain.Project{ID: NewID("prj"), Key: in.GetKey(), Name: in.GetName(), Description: in.GetDescription(),
		TemplateID: templateIDOf(ctx, f.store, in.GetTemplateId()), ChannelName: in.GetChannelName(), VocabularyID: vocabulary}
	if p.TemplateID != "" {
		if _, err := f.store.GetTemplate(ctx, p.TemplateID); err != nil {
			return nil, false, invalidInput(err)
		}
	}
	if in.RetentionDays != nil {
		days := int(in.GetRetentionDays())
		p.RetentionDays = &days
	}
	op, created, err := f.store.ProvisionResource(ctx, &domain.ProvisionInput{
		Key: key, RequestHash: hash, RunID: c.GetRunId(), HiveProjectID: req.GetHiveProjectId(), Project: p,
		Respond: respondWith(resp, func() error {
			resp.Project, resp.Revision = &flowv1.FlowProject{}, 1
			err := fromREST(projectToResponse(p), resp.Project)
			resp.Project.HiveProjectId = req.GetHiveProjectId()
			return err
		}),
	})
	if err != nil {
		return nil, false, provisionedErr(err)
	}
	if !created { // another call with the key was first
		resp.Reset()
		return resp, false, wire.Unmarshal([]byte(op.Response), resp)
	}
	f.audit(ctx, domain.AuditEventProvisionedCreated, caller, c, domain.ProvisionedProject, p.ID)
	return resp, true, nil
}

func (f *flowPart) ProvisionInstance(ctx context.Context, caller string, req *flowv1.ProvisionWorkflowInstanceRequest) (*flowv1.ProvisionWorkflowInstanceResponse, bool, error) {
	c := req.GetContext()
	if err := checkExecution(c, req.GetIdempotencyKey()); err != nil {
		return nil, false, err
	}
	norm := proto.CloneOf(req)
	norm.IdempotencyKey = ""
	hash, err := provisioning.Fingerprint(norm)
	if err != nil {
		return nil, false, err
	}
	key := replayKey(caller, c, opProvisionInstance, req.GetIdempotencyKey())
	resp := &flowv1.ProvisionWorkflowInstanceResponse{}
	if done, err := f.replayed(ctx, key, hash, resp); done || err != nil {
		return resp, false, err
	}

	if req.GetInstance().GetTeamId() != c.GetTeamId() {
		return nil, false, delegationDenied()
	}
	if req.GetHiveProjectId() == "" {
		return nil, false, fmt.Errorf("%w: hive_project_id is required", domain.ErrValidation)
	}
	defer f.svc.AdmitNexusUse()() // until the instance is saved
	inst, held, err := f.newInstance(ctx, req)
	if err != nil {
		return nil, false, err
	}
	runtime, err := runtimeDefaults(req.GetRuntime())
	if err != nil {
		return nil, false, err
	}
	publication, err := newPolicies(req, inst)
	if err != nil {
		return nil, false, err
	}
	policyJSON := ""
	if publication != nil {
		raw, err := wire.Marshal(publication)
		if err != nil {
			return nil, false, err
		}
		policyJSON = string(raw)
	}
	op, created, err := f.store.ProvisionResource(ctx, &domain.ProvisionInput{
		Key: key, RequestHash: hash, RunID: c.GetRunId(), HiveProjectID: req.GetHiveProjectId(), Instance: inst,
		HeldAutoStart: held, Runtime: runtime, MergePolicy: int32(req.GetMergePolicy()), PublicationPolicy: policyJSON,
		Respond: respondWith(resp, func() error {
			resp.Instance, resp.Revision, resp.PublicationPolicy = &flowv1.WorkflowInstance{}, 1, publication
			if req.GetMergePolicy() != 0 {
				resp.MergePolicy = &flowv1.InstanceMergePolicy{MergePolicy: req.GetMergePolicy(), Revision: 1}
			}
			return fromREST(instanceToResponse(inst), resp.Instance)
		}),
	})
	if err != nil {
		return nil, false, provisionedErr(err)
	}
	if !created {
		resp.Reset()
		return resp, false, wire.Unmarshal([]byte(op.Response), resp)
	}
	f.audit(ctx, domain.AuditEventProvisionedCreated, caller, c, domain.ProvisionedInstance, inst.ID)
	f.svc.RecordResourceScope(ctx, inst, nil, c.GetActorSubject())
	return resp, true, nil
}

// newInstance checks the board of req as POST /v1/instances does, with the
// rights of the person. held is the auto_start that waits for EnableInstance.
func (f *flowPart) newInstance(ctx context.Context, req *flowv1.ProvisionWorkflowInstanceRequest) (inst *domain.WorkflowInstance, held string, err error) {
	c := req.GetContext()
	var in CreateInstanceInput
	if err := toREST(req.GetInstance(), &in.Body); err != nil {
		return nil, "", invalidInput(err)
	}
	b := &in.Body
	if strings.TrimSpace(b.Name) == "" || b.TemplateID == "" {
		return nil, "", fmt.Errorf("%w: instance.name and instance.template_id are required", domain.ErrValidation)
	}
	if err := validKeyOrEmpty(b.Key); err != nil {
		return nil, "", invalidInput(err)
	}
	projectID := projectIDOf(ctx, f.store, b.ProjectID)
	if projectID != "" {
		// Only the Flow project of the same Hive project, whose team was checked.
		hive, err := f.store.HiveProjectOf(ctx, projectID)
		if err != nil {
			return nil, "", err
		}
		if hive != req.GetHiveProjectId() {
			return nil, "", delegationDenied()
		}
	}
	tmpl, err := f.store.GetTemplate(ctx, templateIDOf(ctx, f.store, b.TemplateID))
	if err != nil {
		return nil, "", invalidInput(err)
	}
	uiCfg, err := parseUIConfig(b.UIConfig)
	if err != nil {
		return nil, "", invalidInput(err)
	}
	id := NewID("ins")
	inst = &domain.WorkflowInstance{
		ID: id, Key: b.Key, TemplateID: tmpl.ID, TemplateVersion: tmpl.Version, TeamID: b.TeamID,
		Lead: strings.TrimSpace(b.Lead), ProjectID: projectID, Name: b.Name, Status: domain.InstanceStatusActive,
		IntegrationConfigs: toDomainIntegrationConfigs(id, b.IntegrationConfigs), UIConfig: uiCfg,
		Rules: b.Rules, AcceptsItemsFrom: b.AcceptsItemsFrom,
	}
	check := *inst
	if check.Key == "" {
		check.Key = domain.KeyFromName(inst.Name, "instance")
	}
	if err := f.svc.CheckInstanceRules(ctx, &check); err != nil {
		return nil, "", invalidInput(err)
	}
	cfgs := inst.IntegrationConfigs
	if len(inst.Rules) > 0 || len(cfgs) > 0 {
		// Some rules and settings need rights of their own: the person's.
		id, err := f.authz.provisioningActor(ctx, c.GetActorIssuer(), c.GetActorSubject(), c.GetTeamId())
		if err != nil {
			return nil, "", err
		}
		actorCtx := flowauth.ContextWithIdentity(ctx, id)
		for _, err := range []error{
			checkWakeRules(actorCtx, f.authz, inst, nil),
			f.svc.CheckInstanceRuntimeConfig(cfgs),
			f.svc.CheckInstanceNexusURLs(inst, cfgs),
			f.svc.CheckInstanceNexusTrust(inst, nil),
			f.svc.CheckInstanceAgentProvider(ctx, cfgs),
			f.svc.CheckInstanceAutoStart(cfgs),
			f.svc.CheckInstancePeerIntake(cfgs),
			f.svc.CheckInstanceMemoryReview(cfgs),
			f.svc.CheckInstanceWorkerSlots(cfgs),
			f.svc.CheckInstanceWorkerRoot(cfgs),
			checkResourceScope(actorCtx, f.svc, f.authz, inst, nil),
			f.svc.CheckInstanceWorkerResources(actorCtx, inst, nil),
		} {
			if err != nil {
				return nil, "", invalidInput(err)
			}
		}
	}
	held, err = holdAutoStart(cfgs)
	return inst, held, err
}

// holdAutoStart takes auto_start out of the runtime config and returns it as
// JSON, or "" if it isn't set. Its name matches in any case, as when it is read.
func holdAutoStart(cfgs []domain.IntegrationConfig) (string, error) {
	held := ""
	for i, ic := range cfgs {
		if !strings.EqualFold(ic.AdapterType, workflow.RuntimeAdapterType) || len(ic.Config) == 0 {
			continue
		}
		cfg := map[string]json.RawMessage{}
		if err := json.Unmarshal(ic.Config, &cfg); err != nil {
			return "", invalidInput(err)
		}
		found := false
		for name, value := range cfg {
			if strings.EqualFold(name, "auto_start") {
				if held != "" {
					return "", fmt.Errorf("%w: auto_start is set twice", domain.ErrValidation)
				}
				held, found = string(value), true
				delete(cfg, name)
			}
		}
		if !found {
			continue
		}
		raw, err := json.Marshal(cfg)
		if err != nil {
			return "", err
		}
		cfgs[i].Config = raw
	}
	return held, nil
}

// bareName is the form of a profile, credential or pool name.
var bareName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// runtimeDefaults checks that r only names things, and returns it as JSON.
func runtimeDefaults(r *flowv1.RuntimeDefaults) (string, error) {
	if r == nil {
		return "", nil
	}
	for field, v := range map[string]string{"profile_ref": r.GetProfileRef(), "credential_ref": r.GetCredentialRef(), "pool": r.GetPool()} {
		if v != "" && !bareName.MatchString(v) {
			return "", fmt.Errorf("%w: runtime.%s is not a name", domain.ErrValidation, field) // the value could be a secret
		}
	}
	raw, err := wire.Marshal(r)
	return string(raw), err
}

// newPolicies checks the merge and publication policy of req, and returns the
// publication policy with its revision and consent, or nil.
func newPolicies(req *flowv1.ProvisionWorkflowInstanceRequest, inst *domain.WorkflowInstance) (*flowv1.PublicationPolicy, error) {
	invalid := func(format string, args ...any) (*flowv1.PublicationPolicy, error) {
		return nil, fmt.Errorf("%w: "+format, append([]any{domain.ErrValidation}, args...)...)
	}
	merge := req.GetMergePolicy()
	if _, known := commonv1.MergePolicy_name[int32(merge)]; !known {
		return invalid("unknown merge_policy")
	}
	in := req.GetPublicationPolicy()
	target := in.GetTarget()
	repository := target != nil
	for _, ic := range inst.IntegrationConfigs {
		repository = repository || strings.EqualFold(ic.AdapterType, "combine") || strings.EqualFold(ic.AdapterType, "github")
	}
	if repository && merge == commonv1.MergePolicy_MERGE_POLICY_UNSPECIFIED {
		return invalid("merge_policy is required for a board with a repository")
	}
	if in == nil {
		return nil, nil
	}
	if in.GetRevision() != 0 || in.GetConsentedByIssuer() != "" || in.GetConsentedBySubject() != "" ||
		in.ConsentedAt != nil || in.ConsentRevokedAt != nil || in.RevocationConfirmedAt != nil {
		return invalid("publication_policy: Flow sets the revision and the consent")
	}
	out := proto.CloneOf(in)
	out.Revision = 1
	switch in.GetApprovalMode() {
	case flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_UNSPECIFIED:
		out.ApprovalMode = flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE
	case flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_HUMAN_EACH_CHANGE:
	case flowv1.PublicationApprovalMode_PUBLICATION_APPROVAL_MODE_LEAD_REVIEWED:
		if target == nil {
			return invalid("publication_policy: standing consent needs a target")
		}
		out.ConsentedByIssuer = req.GetContext().GetActorIssuer()
		out.ConsentedBySubject = req.GetContext().GetActorSubject()
		out.ConsentedAt = timestamppb.New(time.Now().UTC().Truncate(time.Microsecond))
	default:
		return invalid("unknown publication_policy.approval_mode")
	}
	if target != nil && (target.GetProvider() == "" || target.GetUpstreamRepoId() == "" || target.GetUpstreamBaseRef() == "") {
		return invalid("publication_policy.target needs a provider, an upstream_repo_id and an upstream_base_ref")
	}
	if target.GetForkRepoId() != "" {
		if !target.GetForkVerified() {
			return invalid("publication_policy.target: the fork is not verified")
		}
		if merge != commonv1.MergePolicy_MERGE_POLICY_UPSTREAM_ONLY {
			return invalid("merge_policy must be MERGE_POLICY_UPSTREAM_ONLY for a target with a fork")
		}
	}
	if (in.GetPublishGrantId() != "") != (in.GetPublishGrantRevision() > 0) {
		return invalid("publication_policy: publish_grant_id and publish_grant_revision go together")
	}
	return out, nil
}

func (f *flowPart) DeleteProject(ctx context.Context, caller string, req *flowv1.ConditionalDeleteFlowProjectRequest) (*flowv1.ConditionalDeleteFlowProjectResponse, error) {
	norm := proto.CloneOf(req)
	norm.IdempotencyKey = ""
	gone, err := f.remove(ctx, caller, req.GetContext(), req.GetIdempotencyKey(), norm, domain.ConditionalDelete{
		Key: domain.ProvisioningKey{Operation: opDeleteProject}, Kind: domain.ProvisionedProject, ResourceID: req.GetProjectId(),
		CreateOperation: opProvisionProject, CreateKey: req.GetExpectedIdempotencyKey(), Revision: req.GetExpectedRevision(),
	})
	if err != nil {
		return nil, err
	}
	return &flowv1.ConditionalDeleteFlowProjectResponse{ProjectId: req.GetProjectId(), AlreadyRemoved: gone}, nil
}

func (f *flowPart) DeleteInstance(ctx context.Context, caller string, req *flowv1.ConditionalDeleteWorkflowInstanceRequest) (*flowv1.ConditionalDeleteWorkflowInstanceResponse, error) {
	norm := proto.CloneOf(req)
	norm.IdempotencyKey = ""
	gone, err := f.remove(ctx, caller, req.GetContext(), req.GetIdempotencyKey(), norm, domain.ConditionalDelete{
		Key: domain.ProvisioningKey{Operation: opDeleteInstance}, Kind: domain.ProvisionedInstance, ResourceID: req.GetInstanceId(),
		CreateOperation: opProvisionInstance, CreateKey: req.GetExpectedIdempotencyKey(), Revision: req.GetExpectedRevision(),
	})
	if err != nil {
		return nil, err
	}
	return &flowv1.ConditionalDeleteWorkflowInstanceResponse{InstanceId: req.GetInstanceId(), AlreadyRemoved: gone}, nil
}

func (f *flowPart) remove(ctx context.Context, caller string, c *commonv1.DelegatedExecutionContext, key string, norm proto.Message, in domain.ConditionalDelete) (bool, error) {
	if err := checkExecution(c, key, in.CreateKey); err != nil {
		return false, err
	}
	if in.ResourceID == "" || in.Revision <= 0 {
		return false, fmt.Errorf("%w: the ID and expected_revision are required", domain.ErrValidation)
	}
	var err error
	if in.RequestHash, err = provisioning.Fingerprint(norm); err != nil {
		return false, err
	}
	in.Key = replayKey(caller, c, in.Key.Operation, key)
	gone, err := f.store.DeleteProvisioned(ctx, in)
	if err != nil {
		return false, provisionedErr(err)
	}
	if !gone {
		f.audit(ctx, domain.AuditEventProvisionedRemoved, caller, c, in.Kind, in.ResourceID)
	}
	return gone, nil
}

func (f *flowPart) EnableInstance(ctx context.Context, instanceID string) error {
	if err := f.store.EnableProvisionedInstance(ctx, instanceID); err != nil {
		return err
	}
	f.svc.CheckAutoStart(ctx, instanceID)
	return nil
}

func (f *flowPart) audit(ctx context.Context, event domain.AuditEventType, caller string, c *commonv1.DelegatedExecutionContext, kind domain.ProvisionedKind, id string) {
	recordProvisioningAudit(ctx, f.store, event, caller, c, map[string]any{"kind": kind, "id": id})
}

// recordProvisioningAudit records both identities of a provisioning call.
func recordProvisioningAudit(ctx context.Context, store domain.Store, event domain.AuditEventType, caller string, c *commonv1.DelegatedExecutionContext, extra map[string]any) {
	payload := map[string]any{"caller": caller, "actor_issuer": c.GetActorIssuer(), "actor_subject": c.GetActorSubject(),
		"team_id": c.GetTeamId(), "plan_id": c.GetPlanId(), "run_id": c.GetRunId(), "step_id": c.GetStepId()}
	for k, v := range extra {
		payload[k] = v
	}
	raw, err := json.Marshal(payload)
	if err == nil {
		err = store.RecordAuditEvent(context.WithoutCancel(ctx), &domain.AuditEvent{Type: event, AgentID: c.GetActorSubject(), Payload: raw})
	}
	if err != nil {
		log.Error("record provisioning audit event", "event", event, "err", err)
	}
}
