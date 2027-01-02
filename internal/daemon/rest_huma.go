// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// codedProblem is a problem with a code for programs (workfort.common.v1.Problem).
type codedProblem struct {
	huma.ErrorModel
	Code string `json:"code,omitempty"`
}

// forbidden is a 403 with a code.
func forbidden(code string, err error) error {
	return &codedProblem{ErrorModel: huma.ErrorModel{Status: http.StatusForbidden, Title: http.StatusText(http.StatusForbidden), Detail: err.Error()}, Code: code}
}

// mapDomainErr converts a domain error to a Huma error with the appropriate
// HTTP status code. Returns nil if err is nil. An error it doesn't know becomes
// a 500 without details, and is logged.
func mapDomainErr(err error) error {
	if err == nil {
		return nil
	}
	var chatErr *domain.ChatError
	switch {
	// These before ErrHookFailed: a merge or publish hook refuses with them too.
	case errors.Is(err, domain.ErrMergePolicyDenied):
		return forbidden("merge_policy_denied", err)
	case errors.Is(err, domain.ErrCredentialRestricted):
		return forbidden("credential_restricted", err)
	case errors.Is(err, domain.ErrMissingRight):
		return forbidden("missing_right", err)
	case errors.Is(err, domain.ErrNotProjectLead):
		return forbidden("not_project_lead", err)
	case errors.Is(err, domain.ErrLeadUnknown):
		return &codedProblem{ErrorModel: huma.ErrorModel{Status: http.StatusServiceUnavailable, Title: http.StatusText(http.StatusServiceUnavailable), Detail: err.Error()}, Code: "project_lead_unknown"}
	case errors.Is(err, domain.ErrAttachmentAccessUnknown):
		return huma.NewError(http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, domain.ErrNeedsTypeTag):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrCommitNotApproved), errors.Is(err, domain.ErrPullRequestChanged),
		errors.Is(err, domain.ErrChecksNotPassed), errors.Is(err, domain.ErrGateSubjectMismatch), errors.Is(err, domain.ErrReleaseStale),
		errors.Is(err, domain.ErrAttachmentInUse), errors.Is(err, domain.ErrIdempotencyConflict):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrRevisionMismatch):
		return &codedProblem{ErrorModel: huma.ErrorModel{Status: http.StatusConflict, Title: http.StatusText(http.StatusConflict), Detail: err.Error()}, Code: "revision_mismatch"}
	case errors.Is(err, domain.ErrCombineUnavailable):
		return &codedProblem{ErrorModel: huma.ErrorModel{Status: http.StatusServiceUnavailable, Title: http.StatusText(http.StatusServiceUnavailable), Detail: err.Error()}, Code: "combine_unavailable"}
	// Checked before the rest: a blocking hook failure wraps the forge's own error
	// (e.g. a GitHub 404/403), which must not masquerade as the work item
	// itself being missing or forbidden.
	case errors.Is(err, domain.ErrHookFailed):
		return huma.NewError(http.StatusBadGateway, err.Error())
	case errors.Is(err, workflow.ErrReportTooLarge):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	// Before the rest, which it can wrap. What the storage said names its address.
	case errors.Is(err, workflow.ErrStorageUnavailable):
		log.Warn("object storage", "err", err)
		return huma.NewError(http.StatusServiceUnavailable, workflow.ErrStorageUnavailable.Error()+"; try again")
	case errors.Is(err, workflow.ErrDirectUploadsOff):
		return huma.NewError(http.StatusNotImplemented, err.Error())
	case errors.Is(err, workflow.ErrUploadRateLimited):
		return huma.NewError(http.StatusTooManyRequests, err.Error())
	case errors.Is(err, workflow.ErrUploadIncomplete):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrMediaQuotaExceeded):
		return huma.NewError(http.StatusInsufficientStorage, domain.ErrMediaQuotaExceeded.Error())
	case errors.Is(err, workflow.ErrAttachmentTooLarge):
		return huma.NewError(http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, domain.ErrHandInRefused), errors.Is(err, domain.ErrGateSubjectRefused), errors.Is(err, domain.ErrSignatureRequired):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		return huma.NewError(http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrAlreadyExists):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrHasDependencies):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidGuard):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrGuardDenied):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrInvalidTransition):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrNotAtGateStep):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrGateRequiresApproval):
		return huma.NewError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, domain.ErrPermissionDenied):
		return huma.NewError(http.StatusForbidden, err.Error())
	case errors.Is(err, domain.ErrProjectHasBot):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrStaleWrite):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidState):
		return huma.NewError(http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrValidation):
		return huma.NewError(http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrRuntimeUnavailable):
		return huma.NewError(http.StatusBadGateway, err.Error())
	// The chat service refused Flow, not the caller: its 401 or 403 must not
	// look like Flow's own. After the domain errors that some of its statuses
	// also have.
	case errors.As(err, &chatErr):
		return huma.NewError(http.StatusBadGateway, err.Error())
	default:
		// The caller only learns that it failed, so the log must say why.
		log.Error("request failed with an unexpected error", "err", err)
		return huma.NewError(http.StatusInternalServerError, "internal error")
	}
}

// --- response converters ---

func templateToResponse(t *domain.WorkflowTemplate) templateDetailResponse {
	steps := make([]stepResponse, len(t.Steps))
	for i, s := range t.Steps {
		sr := stepResponse{
			ID: s.ID, TemplateID: s.TemplateID, Key: s.Key,
			Name: s.Name, Type: string(s.Type), Position: s.Position,
		}
		if s.Approval != nil {
			sr.Approval = &stepApprovalResponse{
				Mode:              string(s.Approval.Mode),
				RequiredApprovers: s.Approval.RequiredApprovers,
				ApproverRoleID:    s.Approval.ApproverRoleID,
				RejectionStepID:   s.Approval.RejectionStepID,
				NoSelfApproval:    s.Approval.NoSelfApproval,
				Subject:           s.Approval.Subject,

				RequireSignature: s.Approval.RequireSignature, AllowNonApproverClose: s.Approval.AllowNonApproverClose,
				HumanOnly: s.Approval.HumanOnly, AllowedApprovers: s.Approval.AllowedApprovers,
			}
		}
		sr.TimedWake = s.TimedWake
		steps[i] = sr
	}
	transitions := make([]transitionResponse, len(t.Transitions))
	for i, tr := range t.Transitions {
		transitions[i] = transitionResponse{
			ID: tr.ID, TemplateID: tr.TemplateID, Key: tr.Key, Name: tr.Name,
			FromStepID: tr.FromStepID, ToStepID: tr.ToStepID,
			Guard: tr.Guard, RequiredRoleID: tr.RequiredRoleID,
		}
	}
	hooks := make([]integrationHookIO, len(t.IntegrationHooks))
	for i, h := range t.IntegrationHooks {
		hooks[i] = integrationHookIO{
			ID: h.ID, TemplateID: h.TemplateID, TransitionID: h.TransitionID,
			Event: h.Event, AdapterType: h.AdapterType, Action: h.Action, Config: h.Config,
		}
	}
	return templateDetailResponse{
		ID: t.ID, Key: t.Key, Name: t.Name, Description: t.Description, Version: t.Version,
		Steps: steps, Transitions: transitions, IntegrationHooks: hooks,
		UIConfig: t.UIConfig, Protected: t.Protected,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func templateHeaderToResponse(t *domain.WorkflowTemplate) templateResponse {
	return templateResponse{
		ID: t.ID, Key: t.Key, Name: t.Name, Description: t.Description, Version: t.Version,
		UIConfig:  t.UIConfig,
		Protected: t.Protected,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func instanceToResponse(i *domain.WorkflowInstance) instanceResponse {
	cfgs := make([]integrationConfigIO, len(i.IntegrationConfigs))
	for idx, c := range i.IntegrationConfigs {
		cfgs[idx] = integrationConfigIO{
			ID: c.ID, InstanceID: c.InstanceID, AdapterType: c.AdapterType, Config: c.Config,
		}
	}
	return instanceResponse{
		ID: i.ID, Key: i.Key, TemplateID: i.TemplateID, TemplateVersion: i.TemplateVersion,
		TeamID: i.TeamID, Lead: i.Lead, ProjectID: i.ProjectID, Name: i.Name, Status: string(i.Status),
		IntegrationConfigs: cfgs,
		UIConfig:           i.UIConfig,
		Rules:              i.Rules,
		AcceptsItemsFrom:   i.AcceptsItemsFrom,
		MaxWIP:             i.MaxWIP,
		Protected:          i.Protected,
		CreatedAt:          i.CreatedAt, UpdatedAt: i.UpdatedAt,
	}
}

// instanceWithWarnings is the answer for one instance, with what is wrong with
// its setup.
func instanceWithWarnings(ctx context.Context, svc *workflow.Service, i *domain.WorkflowInstance) instanceResponse {
	out := instanceToResponse(i)
	if w := svc.InstanceLeadWarning(ctx, i); w != "" {
		out.Warnings = []string{w}
	}
	return out
}

// tagFilter reads the tags a listing filters by, each also as a
// comma-separated list. An item must have all of them.
func tagFilter(tags []string) ([]string, error) {
	return domain.NormalizeTags(splitList(strings.Join(tags, ",")))
}

// instanceTagCounts returns the tags in use on an instance's items, or nil when
// the caller may not read its items.
func instanceTagCounts(ctx context.Context, store domain.Store, authz *AuthzService, id string) (*[]domain.TagCount, error) {
	if requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, id)) != nil {
		return nil, nil
	}
	counts, err := store.CountTags(ctx, id)
	if err != nil {
		return nil, err
	}
	return &counts, nil
}

func workItemToResponse(w *domain.WorkItem) workItemResponse {
	links := make([]externalLinkResponse, len(w.ExternalLinks))
	for i, l := range w.ExternalLinks {
		links[i] = externalLinkResponse{
			ID: l.ID, WorkItemID: l.WorkItemID, ServiceType: l.ServiceType,
			Adapter: l.Adapter, ExternalID: l.ExternalID, URL: l.URL,
		}
	}
	return workItemResponse{
		ID: w.ID, InstanceID: w.InstanceID, Title: w.Title, Description: w.Description,
		CurrentStepID: w.CurrentStepID, AssignedAgentID: w.AssignedAgentID,
		Priority: string(w.Priority), Fields: w.Fields, ApprovedCommit: w.ApprovedCommit, Tags: w.Tags, ExternalLinks: links,
		MilestoneID: w.MilestoneID, Bucket: string(w.Bucket), Rank: w.Rank, Horizon: string(w.Horizon),
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

// resolveActorFromContext returns who makes the request: the authenticated
// caller. Only without one does the name the client sent count.
func resolveActorFromContext(ctx context.Context, named string) string {
	return cmp.Or(strings.TrimSpace(callerID(ctx)), strings.TrimSpace(named), "anonymous")
}

// namedActor returns the actor the client named, for recording, or who makes
// the request if the client named nobody or themselves by any of their names.
// It must not decide anything for an authenticated caller.
func namedActor(ctx context.Context, named string) string {
	named = strings.TrimSpace(named)
	if named == "" || slices.ContainsFunc(callerIDs(ctx), func(id string) bool { return strings.EqualFold(id, named) }) {
		return resolveActorFromContext(ctx, "")
	}
	return named
}

// callerID is the authenticated caller's canonical name, or "".
func callerID(ctx context.Context) string {
	if ids := callerIDs(ctx); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

// callerIDs returns every name of the authenticated caller, canonical first.
func callerIDs(ctx context.Context) []string {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || strings.TrimSpace(id.CanonicalName()) == "" {
		return nil
	}
	return []string{id.CanonicalName(), id.Subject}
}

// callerGroups returns the authenticated caller's identity groups.
func callerGroups(ctx context.Context) []string {
	id, _ := flowauth.IdentityFromContext(ctx)
	return id.Groups
}

// callerAuthMethod returns how the caller authenticated, or "".
func callerAuthMethod(ctx context.Context) string {
	id, _ := flowauth.IdentityFromContext(ctx)
	return id.AuthMethod
}

func historyToResponse(h *domain.TransitionHistory) historyResponse {
	return historyResponse{
		ID: h.ID, WorkItemID: h.WorkItemID, FromStepID: h.FromStepID, ToStepID: h.ToStepID,
		TransitionID: h.TransitionID, TriggeredBy: h.TriggeredBy, OnBehalfOf: h.OnBehalfOf, Reason: h.Reason, Report: h.Report,
		Timestamp: h.Timestamp, PrincipalKind: h.PrincipalKind, Principal: h.Principal,
	}
}

// --- template routes ---

func registerTemplateRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	guard := newConfigGuard(store, authz)
	huma.Register(api, huma.Operation{
		OperationID: "list-templates",
		Method:      http.MethodGet,
		Path:        "/v1/templates",
		Summary:     "List workflow templates",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, input *struct{}) (*TemplateListOutput, error) {
		if err := requireAuthz(ctx, authz, "template:read", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		templates, err := store.ListTemplates(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]templateResponse, len(templates))
		for i, t := range templates {
			resp[i] = templateHeaderToResponse(t)
		}
		return &TemplateListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-template",
		Method:        http.MethodPost,
		Path:          "/v1/templates",
		Summary:       "Create a workflow template",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Templates"},
	}, func(ctx context.Context, input *CreateTemplateInput) (*TemplateOutput, error) {
		if err := requireAuthz(ctx, authz, "template:write", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := guard.create(ctx, input.ConfigApply, domain.ConfigKindTemplate); err != nil {
			return nil, err
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindTemplate, input.Body.Name, false, &input.Body.Protected); err != nil {
			return nil, mapDomainErr(err)
		}
		uiCfg, err := parseUIConfig(input.Body.UIConfig)
		if err != nil {
			return nil, err
		}
		if err := validKeyOrEmpty(input.Body.Key); err != nil {
			return nil, mapDomainErr(err)
		}
		t := &domain.WorkflowTemplate{
			ID:          NewID("tpl"),
			Key:         input.Body.Key,
			Name:        input.Body.Name,
			Description: input.Body.Description,
			Version:     1,
			UIConfig:    uiCfg,
			Protected:   input.Body.Protected,
		}
		if err := store.CreateTemplate(ctx, t); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindTemplate, t.ID); err != nil {
			return nil, err
		}
		created, err := store.GetTemplate(ctx, t.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &TemplateOutput{Body: templateToResponse(created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-template",
		Method:      http.MethodGet,
		Path:        "/v1/templates/{id}",
		Summary:     "Get a workflow template",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, input *IDPathInput) (*TemplateOutput, error) {
		input.ID = templateIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "template:read", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		t, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &TemplateOutput{Body: templateToResponse(t)}
		if err := addTemplateSetup(ctx, store, t, &out.Body); err != nil {
			return nil, mapDomainErr(err)
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-template",
		Method:      http.MethodPatch,
		Path:        "/v1/templates/{id}",
		Summary:     "Update a workflow template",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, input *PatchTemplateInput) (*TemplateOutput, error) {
		input.ID = templateIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "template:write", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		uiCfg, err := parseUIConfig(input.Body.UIConfig)
		if err != nil {
			return nil, err
		}
		existing, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindTemplate, existing.ID, existing.Key); err != nil {
			return nil, err
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindTemplate, existing.Key, existing.Protected, input.Body.Protected); err != nil {
			return nil, mapDomainErr(err)
		}
		old := *existing // the slices are replaced below, never changed
		existing.SetProtected = input.Body.Protected
		if input.Body.UIConfig != nil {
			existing.UIConfig = uiCfg
		}
		if input.Body.Name != "" {
			existing.Name = input.Body.Name
		}
		if input.Body.Key != "" {
			if err := domain.ValidateKey(input.Body.Key); err != nil {
				return nil, mapDomainErr(err)
			}
			existing.Key = input.Body.Key
		}
		if input.Body.Description != "" {
			existing.Description = input.Body.Description
		}
		if input.Body.ClearDescription {
			existing.Description = ""
		}
		if input.Body.Steps != nil {
			existing.Steps = make([]domain.Step, len(input.Body.Steps))
			for i, s := range input.Body.Steps {
				step := domain.Step{
					ID: s.ID, TemplateID: input.ID, Key: s.Key,
					Name: s.Name, Type: domain.StepType(s.Type),
					Position: s.Position, TimedWake: s.TimedWake,
				}
				if step.TimedWake != nil {
					if err := step.TimedWake.Validate(); err != nil {
						return nil, huma.Error422UnprocessableEntity("step " + strconv.Quote(s.Key) + ": " + err.Error())
					}
				}
				if s.Approval != nil {
					step.Approval = &domain.ApprovalConfig{
						Mode:              domain.ApprovalMode(s.Approval.Mode),
						RequiredApprovers: s.Approval.RequiredApprovers,
						ApproverRoleID:    s.Approval.ApproverRoleID,
						RejectionStepID:   s.Approval.RejectionStepID,
						NoSelfApproval:    s.Approval.NoSelfApproval,
						Subject:           s.Approval.Subject,

						RequireSignature: s.Approval.RequireSignature, AllowNonApproverClose: s.Approval.AllowNonApproverClose,
						HumanOnly: s.Approval.HumanOnly, AllowedApprovers: s.Approval.AllowedApprovers,
					}
				}
				existing.Steps[i] = step
			}
			if err := domain.ValidateGateSubjects(existing.Steps); err != nil {
				return nil, huma.Error422UnprocessableEntity(err.Error())
			}
		}
		if input.Body.Transitions != nil {
			existing.Transitions = make([]domain.Transition, len(input.Body.Transitions))
			for i, tr := range input.Body.Transitions {
				existing.Transitions[i] = domain.Transition{
					ID: tr.ID, TemplateID: input.ID, Key: tr.Key,
					Name: tr.Name, FromStepID: tr.FromStepID,
					ToStepID: tr.ToStepID, Guard: tr.Guard,
					RequiredRoleID: tr.RequiredRoleID,
				}
			}
		}
		oldHooks := existing.IntegrationHooks
		if input.Body.IntegrationHooks != nil {
			existing.IntegrationHooks = make([]domain.IntegrationHook, len(input.Body.IntegrationHooks))
			for i, h := range input.Body.IntegrationHooks {
				hid := strings.TrimSpace(h.ID)
				if hid == "" {
					hid = NewID("ih")
				}
				ev := strings.TrimSpace(h.Event)
				if ev == "" {
					ev = "on_transition"
				}
				existing.IntegrationHooks[i] = domain.IntegrationHook{
					ID: hid, TemplateID: input.ID, TransitionID: h.TransitionID,
					Event: ev, AdapterType: h.AdapterType, Action: h.Action, Config: h.Config,
				}
			}
		}
		if err := domain.ValidateTemplateRefs(existing); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if err := domain.ValidateReleaseHooks(existing); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if err := workflow.CheckImportedHooks(existing); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if input.Body.IntegrationHooks != nil {
			defer svc.AdmitNexusUse()()
			if err := svc.CheckTemplateNexusURLs(existing.IntegrationHooks); err != nil {
				return nil, mapAgentProviderErr(err)
			}
			if err := svc.CheckTemplateNexusTrust(existing.IntegrationHooks, oldHooks); err != nil {
				return nil, mapAgentProviderErr(err)
			}
		}
		if err := svc.CheckTemplateChange(ctx, &old, existing, callerAuthMethod(ctx), approverOf(ctx, svc)); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := store.UpdateTemplate(ctx, existing); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindTemplate, existing.ID); err != nil {
			return nil, err
		}
		updated, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &TemplateOutput{Body: templateToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-template",
		Method:        http.MethodDelete,
		Path:          "/v1/templates/{id}",
		Summary:       "Delete a workflow template",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Templates"},
	}, func(ctx context.Context, input *DeleteObjectInput) (*struct{}, error) {
		input.ID = templateIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "template:write", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindTemplate, input.ID, input.ID); err != nil {
			return nil, err
		}
		existing, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindTemplate, existing.Key, existing.Protected, nil); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := svc.CheckTemplateChange(ctx, existing, nil, callerAuthMethod(ctx), approverOf(ctx, svc)); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := store.DeleteTemplate(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		guard.deleted(ctx, domain.ConfigKindTemplate, input.ID)
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "seed-templates",
		Method:      http.MethodPost,
		Path:        "/v1/templates/seed",
		Summary:     "Idempotently seed built-in Flow workflow templates",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, _ *struct{}) (*TemplateListOutput, error) {
		if err := requireAuthz(ctx, authz, "template:write", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
			return nil, mapDomainErr(err)
		}
		templates, err := store.ListTemplates(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]templateResponse, len(templates))
		for i, t := range templates {
			resp[i] = templateHeaderToResponse(t)
		}
		return &TemplateListOutput{Body: resp}, nil
	})
}

// --- instance routes ---

func registerInstanceRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	guard := newConfigGuard(store, authz)
	huma.Register(api, huma.Operation{
		OperationID: "list-instances",
		Method:      http.MethodGet,
		Path:        "/v1/instances",
		Summary:     "List workflow instances",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *ListInstancesInput) (*InstanceListOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		instances, err := store.ListInstances(ctx, input.TeamID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		instances = authz.ReadableInstances(ctx, "instance:read", instances)
		resp := make([]instanceResponse, len(instances))
		for i, inst := range instances {
			resp[i] = instanceToResponse(inst)
		}
		return &InstanceListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-instance",
		Method:        http.MethodPost,
		Path:          "/v1/instances",
		Summary:       "Create a workflow instance",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Instances"},
	}, func(ctx context.Context, input *CreateInstanceInput) (*InstanceOutput, error) {
		input.Body.TemplateID = templateIDOf(ctx, store, input.Body.TemplateID)
		input.Body.ProjectID = projectIDOf(ctx, store, input.Body.ProjectID)
		if err := validKeyOrEmpty(input.Body.Key); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveProject(ctx, input.Body.ProjectID)); err != nil {
			return nil, err
		}
		if err := guard.create(ctx, input.ConfigApply, domain.ConfigKindInstance); err != nil {
			return nil, err
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindInstance, input.Body.Name, false, &input.Body.Protected); err != nil {
			return nil, mapDomainErr(err)
		}
		uiCfg, err := parseUIConfig(input.Body.UIConfig)
		if err != nil {
			return nil, err
		}
		// Snapshot template version
		tmpl, err := store.GetTemplate(ctx, input.Body.TemplateID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		instID := NewID("ins")
		inst := &domain.WorkflowInstance{
			ID:                 instID,
			Key:                input.Body.Key,
			TemplateID:         input.Body.TemplateID,
			TemplateVersion:    tmpl.Version,
			TeamID:             input.Body.TeamID,
			Lead:               strings.TrimSpace(input.Body.Lead),
			ProjectID:          input.Body.ProjectID,
			Name:               input.Body.Name,
			Status:             domain.InstanceStatusActive,
			IntegrationConfigs: toDomainIntegrationConfigs(instID, input.Body.IntegrationConfigs),
			UIConfig:           uiCfg,
			Rules:              input.Body.Rules,
			AcceptsItemsFrom:   input.Body.AcceptsItemsFrom,
			MaxWIP:             input.Body.MaxWIP,
			Protected:          input.Body.Protected,
		}
		// The rules are checked with the key the instance will get.
		check := *inst
		if check.Key == "" {
			check.Key = domain.KeyFromName(inst.Name, "instance")
		}
		if err := svc.CheckInstanceRules(ctx, &check); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := checkWakeRules(ctx, authz, inst, nil); err != nil {
			return nil, err
		}
		defer svc.AdmitNexusUse()()
		if err := svc.CheckInstanceNexusTrust(inst, nil); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceRuntimeConfig(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceNexusURLs(inst, inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceAgentProvider(ctx, inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceAutoStart(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstancePeerIntake(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceMemoryReview(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceWorkerSlots(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceWorkerRoot(inst.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := checkResourceScope(ctx, svc, authz, inst, nil); err != nil {
			return nil, err
		}
		if err := svc.CheckInstanceWorkerResources(ctx, inst, nil); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := store.CreateInstance(ctx, inst); err != nil {
			return nil, mapDomainErr(err)
		}
		svc.RecordResourceScope(ctx, inst, nil, resolveActorFromContext(ctx, ""))
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindInstance, inst.ID); err != nil {
			return nil, err
		}
		created, err := store.GetInstance(ctx, inst.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &InstanceOutput{Body: instanceWithWarnings(ctx, svc, created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-instance",
		Method:      http.MethodGet,
		Path:        "/v1/instances/{id}",
		Summary:     "Get a workflow instance",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *IDPathInput) (*InstanceOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "instance:read", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		inst, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := instanceWithWarnings(ctx, svc, inst)
		if out.TagCounts, err = instanceTagCounts(ctx, store, authz, inst.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		return &InstanceOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-instance",
		Method:      http.MethodPatch,
		Path:        "/v1/instances/{id}",
		Summary:     "Update a workflow instance",
		Description: "A new team_id or project_id moves the instance with its items; a new project needs instance:write there too. Refused with 409, listing the items, while open items are in milestones of the old team or project. Adding or changing a rule with a wake action needs schedule:write too.",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *PatchInstanceInput) (*InstanceOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		uiCfg, err := parseUIConfig(input.Body.UIConfig)
		if err != nil {
			return nil, err
		}
		existing, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindInstance, existing.ID, existing.Key); err != nil {
			return nil, err
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindInstance, existing.Key, existing.Protected, input.Body.Protected); err != nil {
			return nil, mapDomainErr(err)
		}
		existing.SetProtected = input.Body.Protected
		stored := *existing
		if err := planInstanceMove(ctx, store, authz, existing, input.Body.TeamID, input.Body.ProjectID); err != nil {
			return nil, err
		}
		if input.Body.UIConfig != nil {
			existing.UIConfig = uiCfg
		}
		if input.Body.Name != "" {
			existing.Name = input.Body.Name
		}
		if input.Body.Key != "" {
			if err := domain.ValidateKey(input.Body.Key); err != nil {
				return nil, mapDomainErr(err)
			}
			existing.Key = input.Body.Key
		}
		if input.Body.Lead != nil {
			existing.Lead = strings.TrimSpace(*input.Body.Lead)
		}
		if input.Body.MaxWIP != nil {
			existing.MaxWIP = *input.Body.MaxWIP
		}
		if input.Body.Status != "" {
			existing.Status = domain.InstanceStatus(input.Body.Status)
		}
		if input.Body.IntegrationConfigs != nil {
			existing.IntegrationConfigs = toDomainIntegrationConfigs(existing.ID, input.Body.IntegrationConfigs)
		} else {
			existing.IntegrationConfigs = nil
		}
		if input.Body.Rules != nil {
			existing.Rules = append([]domain.InstanceRule{}, (*input.Body.Rules)...)
		}
		if input.Body.AcceptsItemsFrom != nil {
			existing.AcceptsItemsFrom = append([]string{}, (*input.Body.AcceptsItemsFrom)...)
		}
		// Rules are checked when they, accepts_items_from or the key change,
		// so a target that stopped accepting doesn't block other edits; the
		// engine checks again when the rules run.
		if input.Body.Rules != nil || input.Body.AcceptsItemsFrom != nil || existing.Key != stored.Key {
			if err := svc.CheckInstanceRules(ctx, existing); err != nil {
				return nil, mapDomainErr(err)
			}
		}
		if err := checkWakeRules(ctx, authz, existing, &stored); err != nil {
			return nil, err
		}
		if input.Body.Rules == nil {
			existing.Rules = nil // unchanged
		}
		if input.Body.AcceptsItemsFrom == nil {
			existing.AcceptsItemsFrom = nil // unchanged
		}
		defer svc.AdmitNexusUse()()
		if err := svc.CheckInstanceNexusTrust(existing, &stored); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceRuntimeConfig(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		urlConfigs := existing.IntegrationConfigs
		if input.Body.IntegrationConfigs == nil && existing.Move != nil {
			urlConfigs = stored.IntegrationConfigs // kept, but the new project may not use their nexus_url
		}
		if err := svc.CheckInstanceNexusURLs(existing, urlConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceAgentProvider(ctx, existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceAutoStart(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstancePeerIntake(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceMemoryReview(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceWorkerSlots(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := svc.CheckInstanceWorkerRoot(existing.IntegrationConfigs); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if existing.IntegrationConfigs != nil {
			if err := checkResourceScope(ctx, svc, authz, existing, &stored); err != nil {
				return nil, err
			}
		}
		if err := svc.CheckInstanceWorkerResources(ctx, existing, &stored); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := store.UpdateInstance(ctx, existing); err != nil {
			return nil, mapInstanceUpdateErr(ctx, authz, err)
		}
		svc.RecordInstanceMove(ctx, existing, resolveActorFromContext(ctx, ""))
		if existing.IntegrationConfigs != nil {
			svc.RecordResourceScope(ctx, existing, &stored, resolveActorFromContext(ctx, ""))
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindInstance, existing.ID); err != nil {
			return nil, err
		}
		updated, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		// Turning auto_start on, or raising max_parallel or max_wip, may free
		// slots now.
		svc.CheckAutoStart(ctx, updated.ID)
		if updated.MaxWIP != stored.MaxWIP {
			svc.MaxWIPChanged(ctx, updated.ID)
		}
		return &InstanceOutput{Body: instanceWithWarnings(ctx, svc, updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-rule-runs",
		Method:      http.MethodGet,
		Path:        "/v1/instances/{id}/rule-runs",
		Summary:     "List the most recent runs of an instance's rules",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *ListRuleRunsInput) (*RuleRunListOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "instance:read", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if _, err := store.GetInstance(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		runs, err := store.ListRuleRuns(ctx, input.ID, input.Limit)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		// A run's item IDs are work item data, and its event ID and error can
		// name items too: they need work_item:read as well.
		canItems := requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, input.ID)) == nil
		out := make([]ruleRunResponse, 0, len(runs))
		for _, r := range runs {
			eventID, errText, warnings, itemIDs := r.EventID, r.Error, r.Warnings, r.ItemIDs
			if !canItems {
				eventID, errText, warnings, itemIDs = "", "", nil, []string{}
			}
			out = append(out, ruleRunResponse{ID: r.ID, RuleKey: r.RuleKey, EventID: eventID, Trigger: r.Trigger, Status: r.Status,
				Attempts: r.Attempts, Error: errText, Warnings: warnings, Retries: r.Retries, Depth: r.Depth, ItemIDs: itemIDs, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt})
		}
		return &RuleRunListOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "retry-rule-run",
		Method:      http.MethodPost,
		Path:        "/v1/instances/{id}/rule-runs/{run_id}/retry",
		Summary:     "Retry a run of an instance's rule",
		Description: "Starts a run that failed, or succeeded with warnings, again in the background; list-rule-runs shows the outcome. " +
			"Items it already created are found again, and actions it is finished with are left out. " +
			"Needs instance:write. Refused with 409 for other runs, and when the rule is gone, disabled or changed in an action that already ran.",
		DefaultStatus: http.StatusAccepted,
		Tags:          []string{"Instances"},
	}, func(ctx context.Context, input *RetryRuleRunInput) (*struct{}, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if err := svc.RetryRuleRun(ctx, input.ID, input.RunID, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-instance",
		Method:        http.MethodDelete,
		Path:          "/v1/instances/{id}",
		Summary:       "Delete a workflow instance without work items",
		Description:   "Refused with 409 while the instance has work items, so no item is ever orphaned.",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Instances"},
	}, func(ctx context.Context, input *DeleteObjectInput) (*struct{}, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		existing, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindInstance, existing.ID, existing.Key); err != nil {
			return nil, err
		}
		if err := authz.GuardProtected(ctx, domain.ConfigKindInstance, existing.Key, existing.Protected, nil); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := store.DeleteInstance(ctx, existing.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		guard.deleted(ctx, domain.ConfigKindInstance, existing.ID)
		return nil, nil
	})
}

// --- work item routes ---

func registerWorkItemRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "create-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/instances/{id}/items",
		Summary:     "Create a work item",
		Description: "With an idempotency_key, a repeated request creates no second item: it answers 200 with the item as it is now. " +
			"The same key with a different request is refused with 409, an invalid key with 400. Keys count per caller and instance.",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"WorkItems"},
	}, func(ctx context.Context, input *CreateWorkItemInput) (*CreateWorkItemOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, policy.CapWorkItemCreate, authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		// Verify instance exists
		inst, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		once, before, err := createOnce(ctx, store, input.ID, input.Body.IdempotencyKey, domain.NewWorkItemRequest{
			Title: input.Body.Title, Description: input.Body.Description, AssignedAgentID: input.Body.AssignedAgentID,
			Priority: domain.Priority(input.Body.Priority), Fields: input.Body.Fields,
			MilestoneID: input.Body.MilestoneID, Bucket: domain.Bucket(input.Body.Bucket),
			Rank: input.Body.Rank, BeforeItemID: input.Body.BeforeItemID, AfterItemID: input.Body.AfterItemID,
			Tags: input.Body.Tags, DependsOn: input.Body.DependsOn,
		})
		if err != nil {
			return nil, err
		}
		if before != nil {
			return &CreateWorkItemOutput{Status: http.StatusOK, Body: workItemToResponse(before)}, nil
		}
		// Get template to find first step (lowest position)
		tmpl, err := store.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if len(tmpl.Steps) == 0 {
			return nil, huma.NewError(http.StatusUnprocessableEntity, "template has no steps")
		}
		firstStep := tmpl.Steps[0]
		for _, s := range tmpl.Steps {
			if s.Position < firstStep.Position {
				firstStep = s
			}
		}

		priority := domain.Priority(input.Body.Priority)
		if priority == "" {
			priority = domain.PriorityNormal
		}

		fields, dependsOn, warnings, err := newItemDependencies(ctx, store, authz, input.Body.Fields, input.Body.DependsOn)
		if err != nil {
			return nil, err
		}
		if err := checkNewItemMilestone(ctx, store, authz, input.ID, input.Body.MilestoneID); err != nil {
			return nil, err
		}
		tags, err := domain.CheckedTags(input.Body.Tags)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		w := &domain.WorkItem{
			ID:              NewID("wi"),
			InstanceID:      input.ID,
			Title:           input.Body.Title,
			Description:     input.Body.Description,
			CurrentStepID:   firstStep.ID,
			AssignedAgentID: svc.NormalizeAssignee(ctx, input.Body.AssignedAgentID),
			Priority:        priority,
			Fields:          enrichRequesterField(ctx, inst, tmpl, fields),
			MilestoneID:     input.Body.MilestoneID,
			Bucket:          domain.Bucket(input.Body.Bucket),
			Tags:            tags,
		}
		placement := &domain.WorkItemPlacement{Rank: input.Body.Rank, BeforeItemID: input.Body.BeforeItemID, AfterItemID: input.Body.AfterItemID, DependsOn: dependsOn, Once: once}
		if err := placement.Validate(); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := svc.CheckItemAgentProvider(ctx, w.Fields); err != nil {
			return nil, mapAgentProviderErr(err)
		}
		if err := workflow.CheckTimedWake(tmpl, w, w.CurrentStepID); err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		if before, found, err := createItem(ctx, store, w, placement); err != nil {
			return nil, mapDomainErr(err)
		} else if found {
			return &CreateWorkItemOutput{Status: http.StatusOK, Body: workItemToResponse(before)}, nil
		}
		svc.ItemCreated(ctx, w)
		created, err := store.GetWorkItem(ctx, w.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := workItemToResponse(created)
		resp.Warnings = warnings
		return &CreateWorkItemOutput{Status: http.StatusCreated, Body: resp}, nil
	})

	// It puts an item at a later step, so it takes more than creating one.
	huma.Register(api, huma.Operation{
		OperationID:   "adopt-pull-request",
		Method:        http.MethodPost,
		Path:          "/v1/instances/{id}/adopt-pr",
		Summary:       "Adopt an open upstream pull request Flow did not open (e.g. Dependabot) as a work item waiting at the merge gate",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"WorkItems"},
	}, func(ctx context.Context, input *AdoptPullRequestInput) (*AdoptPullRequestOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		res, err := svc.AdoptPullRequest(ctx, workflow.AdoptPullRequestRequest{
			InstanceID:   input.ID,
			PRNumber:     input.Body.PRNumber,
			Title:        input.Body.Title,
			Description:  input.Body.Description,
			Priority:     domain.Priority(input.Body.Priority),
			ActorAgentID: resolveActorFromContext(ctx, ""),
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &AdoptPullRequestOutput{Status: http.StatusCreated}
		if res.AlreadyAdopted {
			out.Status = http.StatusOK
		}
		out.Body.WorkItem = workItemToResponse(res.WorkItem)
		out.Body.AlreadyAdopted = res.AlreadyAdopted
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-work-items",
		Method:      http.MethodGet,
		Path:        "/v1/instances/{id}/items",
		Summary:     "List work items for an instance",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *ListWorkItemsInput) (*WorkItemListOutput, error) {
		input.ID = instanceIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		tags, err := tagFilter(input.Tag)
		if err != nil {
			return nil, huma.Error422UnprocessableEntity(err.Error())
		}
		items, err := store.ListWorkItemsStacked(ctx, domain.WorkItemFilter{
			Tags:       tags,
			InstanceID: input.ID, StepID: input.StepID, AgentID: input.AgentID, Priority: domain.Priority(input.Priority),
			MilestoneID: input.MilestoneID, Bucket: domain.Bucket(input.Bucket),
			Horizon: domain.WorkItemHorizon(input.Horizon), IncludeIcebox: input.IncludeIcebox,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]workItemResponse, len(items))
		for i, w := range items {
			resp[i] = workItemToResponse(w)
		}
		return &WorkItemListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}",
		Summary:     "Get a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *IDPathInput) (*WorkItemOutput, error) {
		project := authz.ResolveWorkItemProject(ctx, input.ID)
		if err := requireAuthz(ctx, authz, "work_item:read", project); err != nil {
			return nil, err
		}
		w, err := store.GetWorkItem(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := workItemToResponse(w)
		resp.Sharkfin = sharkfinLinkToResponse(svc.SharkfinLink(ctx, w))
		canWrite := requireAuthz(ctx, authz, policy.CapWorkItemTransition, project) == nil
		canComment := requireAuthz(ctx, authz, policy.CapWorkItemCreate, project) == nil
		resp.CanWrite, resp.CanComment = &canWrite, &canComment
		open, err := svc.OpenBlockers(ctx, w.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		blockedBy := append([]string{}, open...) // [] when nothing blocks it
		resp.BlockedBy = &blockedBy
		return &WorkItemOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-work-item",
		Method:      http.MethodPatch,
		Path:        "/v1/items/{id}",
		Summary:     "Update a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *PatchWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		placement := &domain.WorkItemPlacement{
			MilestoneID: input.Body.MilestoneID, Rank: input.Body.Rank,
			BeforeItemID: input.Body.BeforeItemID, AfterItemID: input.Body.AfterItemID,
		}
		if input.Body.Bucket != nil {
			b := domain.Bucket(*input.Body.Bucket)
			placement.Bucket = &b
		}
		if err := placement.Validate(); err != nil {
			return nil, mapDomainErr(err)
		}
		if placement.Empty() {
			placement = nil
		}
		assignee := input.Body.AssignedAgentID
		if assignee != nil {
			normalized := svc.NormalizeAssignee(ctx, *assignee)
			assignee = &normalized
		}
		patch := &domain.WorkItemPatch{
			Placement:         placement,
			Title:             input.Body.Title,
			Description:       input.Body.Description,
			AssignedAgentID:   assignee,
			Fields:            input.Body.Fields,
			FieldsPatch:       input.Body.FieldsPatch,
			ExpectedUpdatedAt: input.Body.ExpectedUpdatedAt,
			DependsOn:         input.Body.DependsOn,
			RemoveDependsOn:   input.Body.RemoveDependsOn,
			Tags:              input.Body.Tags,
			AddTags:           input.Body.AddTags,
			RemoveTags:        input.Body.RemoveTags,
		}
		if input.Body.Priority != nil {
			pr := domain.Priority(*input.Body.Priority)
			patch.Priority = &pr
		}
		updated, warnings, err := patchWorkItem(ctx, store, svc, authz, input.ID, patch)
		if err != nil {
			return nil, err
		}
		resp := workItemToResponse(updated)
		resp.Warnings = warnings
		return &WorkItemOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-history",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/history",
		Summary:     "Get transition history for a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *IDPathInput) (*WorkItemHistoryOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		history, err := store.GetTransitionHistory(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]historyResponse, len(history))
		for i, h := range history {
			resp[i] = historyToResponse(h)
		}
		return &WorkItemHistoryOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-work-item-links",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/links",
		Summary:     "List external forge links for a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *IDPathInput) (*ExternalLinkListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		links, err := store.ListExternalLinks(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]externalLinkResponse, len(links))
		for i, l := range links {
			resp[i] = externalLinkResponse{
				ID: l.ID, WorkItemID: l.WorkItemID, ServiceType: l.ServiceType,
				Adapter: l.Adapter, ExternalID: l.ExternalID, URL: l.URL, RequiredApproval: l.RequiredApproval,
			}
		}
		return &ExternalLinkListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "upsert-work-item-link",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/links",
		Summary:     "Attach or update an external forge link on a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *UpsertExternalLinkInput) (*ExternalLinkOutput, error) {
		link := &domain.ExternalLink{
			WorkItemID:  input.ID,
			ServiceType: input.Body.ServiceType,
			Adapter:     input.Body.Adapter,
			ExternalID:  input.Body.ExternalID,
			URL:         input.Body.URL,
		}
		_, _, blocking := link.BlockedPair()
		ownCap, otherCap := itemLinkCapabilities(link)
		if err := requireAuthz(ctx, authz, ownCap, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if _, err := store.GetWorkItem(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		if !blocking {
			if err := store.UpsertExternalLink(ctx, link); err != nil {
				return nil, mapDomainErr(err)
			}
		} else {
			// Blocking links name an existing item and are kept both ways.
			if err := requireAuthz(ctx, authz, otherCap, authz.ResolveWorkItemProject(ctx, link.ExternalID)); err != nil {
				return nil, err
			}
			if err := store.LinkWorkItems(ctx, link); err != nil {
				if errors.Is(err, domain.ErrValidation) {
					return nil, huma.Error422UnprocessableEntity(err.Error())
				}
				return nil, mapDomainErr(err)
			}
		}
		return &ExternalLinkOutput{Body: externalLinkResponse{
			ID: link.ID, WorkItemID: link.WorkItemID, ServiceType: link.ServiceType,
			Adapter: link.Adapter, ExternalID: link.ExternalID, URL: link.URL, RequiredApproval: link.RequiredApproval,
		}}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-work-item-link",
		Method:        http.MethodDelete,
		Path:          "/v1/items/{id}/links",
		Summary:       "Remove a link from a work item; a link between work items in both directions",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"WorkItems"},
	}, func(ctx context.Context, input *DeleteExternalLinkInput) (*struct{}, error) {
		link := &domain.ExternalLink{
			WorkItemID: input.ID, ServiceType: input.ServiceType, Adapter: input.Adapter, ExternalID: input.ExternalID,
		}
		ownCap, otherCap := itemLinkCapabilities(link)
		if link.Adapter == domain.RuleLinkAdapter {
			_, err := store.GetWorkItem(ctx, link.ExternalID)
			switch {
			case errors.Is(err, domain.ErrNotFound):
				// The other item is gone: only this one is left to protect.
				ownCap, otherCap = policy.CapWorkItemTransition, ""
			case err != nil:
				return nil, mapDomainErr(err)
			}
		}
		if err := requireAuthz(ctx, authz, ownCap, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if otherCap != "" {
			if err := requireAuthz(ctx, authz, otherCap, authz.ResolveWorkItemProject(ctx, link.ExternalID)); err != nil {
				return nil, err
			}
		}
		blocker, blocked, blocking := link.BlockedPair()
		caller := linkCaller(ctx, svc)
		var waived []string
		if blocking {
			var err error
			if waived, err = svc.AuthorizeUnlink(ctx, blocked, []string{blocker}, caller); err != nil {
				return nil, mapDomainErr(err)
			}
		}
		if err := store.DeleteExternalLink(ctx, link); err != nil {
			return nil, mapDomainErr(err)
		}
		svc.AuditUnlinked(ctx, blocked, waived, caller)
		return nil, nil
	})
}

// itemLinkCapabilities returns the capabilities a caller needs to add or
// remove link: own on its work item and other on the item it names ("" when
// it names none). A blocking link changes the blocked item, so that needs
// write and the blocker only read, whichever of them the link is on.
func itemLinkCapabilities(link *domain.ExternalLink) (own, other string) {
	const read, write = policy.CapWorkItemRead, policy.CapWorkItemTransition
	switch {
	case link.Adapter != domain.RuleLinkAdapter:
		return write, ""
	case link.ServiceType == domain.LinkTypeBlocks:
		return read, write
	}
	return write, read
}

func toDomainIntegrationConfigs(instID string, in []integrationConfigIO) []domain.IntegrationConfig {
	if in == nil {
		return nil
	}
	out := make([]domain.IntegrationConfig, len(in))
	for idx, c := range in {
		id := strings.TrimSpace(c.ID)
		if id == "" {
			id = NewID("ic")
		}
		out[idx] = domain.IntegrationConfig{
			ID:          id,
			InstanceID:  instID,
			AdapterType: c.AdapterType,
			Config:      c.Config,
		}
	}
	return out
}

// enrichRequesterField sets the requester of a new item to the caller if the
// client named none. Where the requester may not approve the item, it is always
// the caller; another name the client gave is kept as on_behalf_of.
func enrichRequesterField(ctx context.Context, inst *domain.WorkflowInstance, tmpl *domain.WorkflowTemplate, raw json.RawMessage) json.RawMessage {
	fields := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &fields)
	}
	if fields == nil { // "fields": null
		fields = map[string]any{}
	}
	if id, ok := flowauth.IdentityFromContext(ctx); ok && strings.TrimSpace(id.CanonicalName()) != "" {
		caller := strings.TrimSpace(id.CanonicalName())
		isAR := workflow.RefusesSelfApproval(tmpl) || inst != nil && inst.TemplateID == workflow.BuiltinAccessRequestTemplateID
		if arFlag, ok := fields["access_request"].(bool); ok && arFlag {
			isAR = true
		}
		if named, _ := fields["requester"].(string); isAR && strings.TrimSpace(named) != "" && namedActor(ctx, named) != caller {
			fields["on_behalf_of"] = strings.TrimSpace(named)
		}
		if isAR || fields["requester"] == nil || fields["requester"] == "" {
			fields["requester"] = caller
		}
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return b
}

// --- transition routes ---

// authMethodFromContext is the caller's auth method, or "none".
func authMethodFromContext(ctx context.Context) string {
	if id, ok := flowauth.IdentityFromContext(ctx); ok && id.AuthMethod != "" {
		return id.AuthMethod
	}
	return "none"
}

// logTransitionFailed logs a refused transition request with its caller.
// fromStep is empty when unknown.
func logTransitionFailed(ctx context.Context, input *TransitionWorkItemInput, actor, named, fromStep string, err error) {
	meta := requestMetaFromContext(ctx)
	log.Warn("work item transition failed",
		"work_item", input.ID,
		"transition", input.Body.TransitionID,
		"from_step", fromStep,
		"actor", actor,
		"named_actor", named,
		"remote_addr", meta.RemoteAddr,
		"user_agent", meta.UserAgent,
		"auth_method", authMethodFromContext(ctx),
		"err", err)
}

func registerTransitionRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "transition-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/transition",
		Summary:     "Transition a work item to a new step",
		Tags:        []string{"Transitions"},
	}, func(ctx context.Context, input *TransitionWorkItemInput) (*WorkItemOutput, error) {
		actor, named := resolveActorFromContext(ctx, input.Body.ActorAgentID), namedActor(ctx, input.Body.ActorAgentID)
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			logTransitionFailed(ctx, input, actor, named, "", err)
			return nil, err
		}
		fromStep, _ := svc.CurrentStepID(ctx, input.ID)
		updated, err := svc.TransitionItem(ctx, workflow.TransitionRequest{
			WorkItemID:   input.ID,
			TransitionID: input.Body.TransitionID,
			ActorAgentID: named,
			ActorRoleID:  input.Body.ActorRoleID,
			Reason:       input.Body.Reason,
			Report:       input.Body.Report,

			OverrideWorkCheck: input.Body.OverrideWorkCheck,
			OverrideChecks:    input.Body.OverrideChecks,
			CallerIDs:         callerIDs(ctx),
			CallerGroups:      callerGroups(ctx),
			Caller:            approverOf(ctx, svc),
			AuthMethod:        callerAuthMethod(ctx),
			Actor:             actionActor(ctx, authz, true),
			Authorize: func(ctx context.Context, capability string) error {
				return authz.Authorize(ctx, capability, authz.ResolveWorkItemProject(ctx, input.ID))
			},
		})
		if err != nil {
			logTransitionFailed(ctx, input, actor, named, fromStep, err)
			return nil, mapDomainErr(err)
		}
		meta := requestMetaFromContext(ctx)
		log.Info("work item transitioned",
			"work_item", input.ID,
			"transition", input.Body.TransitionID,
			"from_step", fromStep,
			"to_step", updated.CurrentStepID,
			"actor", actor,
			"named_actor", named,
			"remote_addr", meta.RemoteAddr,
			"user_agent", meta.UserAgent,
			"auth_method", authMethodFromContext(ctx))
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "sync-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/sync",
		Summary:     "Read the item's Nexus jobs once (submitting again a job that failed to submit) or its linked GitHub PR, and reconcile work item state",
		Tags:        []string{"WorkItems"},
		Middlewares: huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *IDPathInput) (*SyncWorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if hasJobs, err := svc.HasNexusJobs(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		} else if hasJobs {
			// Settling a job copies its artifacts, which can take far longer
			// than the server's write timeout.
			extendDeadlines(ctx, workflow.NexusSyncBudget)
			updated, transitioned, jobs, err := svc.SyncNexusJobs(ctx, input.ID)
			if updated == nil {
				return nil, mapDomainErr(err)
			}
			out := &SyncWorkItemOutput{}
			out.Body.WorkItem = workItemToResponse(updated)
			out.Body.Transitioned = transitioned
			for _, j := range jobs {
				out.Body.NexusJobs = append(out.Body.NexusJobs, j.Summary())
			}
			if err != nil {
				out.Body.NexusErrors = err.Error()
			}
			return out, nil
		}
		updated, transitioned, err := svc.SyncGitHubPullRequest(ctx, input.ID, "system:github-sync")
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &SyncWorkItemOutput{}
		out.Body.WorkItem = workItemToResponse(updated)
		out.Body.Transitioned = transitioned
		return out, nil
	})

	// Same capability as approving the publish gate.
	huma.Register(api, huma.Operation{
		OperationID: "update-work-item-pr",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/update-pr",
		Summary:     "Push the work item's public title and body to its linked open GitHub PR",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *UpdateWorkItemPRInput) (*UpdateWorkItemPROutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		res, err := svc.UpdatePullRequest(ctx, workflow.UpdatePullRequestRequest{
			WorkItemID:   input.ID,
			ActorAgentID: resolveActorFromContext(ctx, ""),
			DryRun:       input.Body.DryRun,
			Actor:        actionActor(ctx, authz, true),
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &UpdateWorkItemPROutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "close-work-item-pr",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/close-pr",
		Summary:     "Comment on the linked GitHub PR and close it without merging",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *CloseWorkItemPRInput) (*CloseWorkItemPROutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		res, err := svc.ClosePullRequest(ctx, workflow.ClosePullRequestRequest{
			WorkItemID:   input.ID,
			ActorAgentID: resolveActorFromContext(ctx, ""),
			Comment:      input.Body.Comment,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &CloseWorkItemPROutput{Body: res}, nil
	})
}

// --- approval routes ---

func registerApprovalRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	registerItemGateRoute(api, svc, authz)

	huma.Register(api, huma.Operation{
		OperationID: "approve-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/approve",
		Summary:     "Approve a work item at a gate step, or a new commit on its open GitHub PR",
		Tags:        []string{"Approvals"},
	}, func(ctx context.Context, input *ApproveWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if input.Body.Commit != nil && input.Body.FieldsPatch != nil {
			return nil, huma.Error422UnprocessableEntity("fields_patch cannot be combined with commit")
		}
		if input.Body.Commit != nil && input.Body.TransitionID != "" {
			return nil, huma.Error422UnprocessableEntity("transition_id cannot be combined with commit")
		}
		signature, err := signatureFromJSON(input.Body.Signature)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if input.Body.Commit != nil && input.Body.FirstCommit != "" {
			return nil, huma.Error422UnprocessableEntity("first_commit cannot be combined with commit")
		}
		if input.Body.Commit != nil && signature != nil {
			return nil, huma.Error422UnprocessableEntity("signature cannot be combined with commit")
		}
		if input.Body.Commit != nil {
			updated, err := svc.ApproveCommit(ctx, workflow.ApproveCommitRequest{
				WorkItemID: input.ID,
				Commit:     *input.Body.Commit,
				AgentID:    namedActor(ctx, input.Body.AgentID),
				CallerIDs:  callerIDs(ctx),
				Comment:    input.Body.Comment,
				AuthMethod: callerAuthMethod(ctx),
				Approver:   approverOf(ctx, svc),
			})
			if err != nil {
				return nil, mapDomainErr(err)
			}
			return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
		}
		req := approveRequest(ctx, svc, authz, input.ID, input.Body.AgentID)
		req.Comment, req.FieldsPatch, req.TransitionID = input.Body.Comment, input.Body.FieldsPatch, input.Body.TransitionID
		req.SubjectDigest, req.Signature, req.FirstCommit = input.Body.SubjectDigest, signature, input.Body.FirstCommit
		updated, err := svc.ApproveItem(ctx, req)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "reject-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/reject",
		Summary:     "Reject a work item at a gate step",
		Tags:        []string{"Approvals"},
	}, func(ctx context.Context, input *RejectWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		signature, err := signatureFromJSON(input.Body.Signature)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		req := rejectRequest(ctx, svc, input.ID, input.Body.AgentID)
		req.Comment, req.Signature = input.Body.Comment, signature
		updated, err := svc.RejectItem(ctx, req)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-gate-card",
		Method:        http.MethodPost,
		Path:          "/v1/items/{id}/gate-card",
		Summary:       "Post a Sharkfin question card whose answer approves or rejects a work item at its gate step",
		Description:   "The answer is applied as the responder's approval or rejection, so the gate's guards and approver checks apply to the responder. Earlier open cards of the item at the step are superseded.",
		Tags:          []string{"Approvals"},
		DefaultStatus: http.StatusCreated,
		Middlewares:   huma.Middlewares{withResponseController},
	}, func(ctx context.Context, input *CreateGateCardInput) (*GateCardOutput, error) {
		if err := requireAuthz(ctx, authz, policy.CapWorkItemTransition, authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if externalCaller(ctx) && (len(input.Body.AttachmentIDs) > 0 ||
			slices.ContainsFunc(input.Body.Options, func(o gateCardOptionBody) bool { return o.AttachmentID != "" })) {
			return nil, huma.Error403Forbidden(externalCopyRefused)
		}
		req := workflow.CreateGateCardRequest{
			WorkItemID: input.ID, Channel: input.Body.Channel, Question: input.Body.Question,
			AllowOther: input.Body.AllowOther, OtherAction: input.Body.OtherAction, For: input.Body.For, ReplyTo: input.Body.ReplyTo,
			AttachmentIDs: input.Body.AttachmentIDs, ItemAttachmentIDs: input.Body.ItemAttachmentIDs,
			Actor: resolveActorFromContext(ctx, ""), Person: tokenPerson(ctx),
		}
		for _, o := range input.Body.Options {
			req.Options = append(req.Options, domain.GateCardOption{ID: o.ID, Label: o.Label, Action: o.Action, TransitionID: o.TransitionID, AttachmentID: o.AttachmentID})
		}
		// Copying a clip may take longer than the server's timeouts.
		extendDeadlines(ctx, workflow.GateCardBudget+10*time.Second)
		card, err := svc.CreateGateCard(ctx, req)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &GateCardOutput{Body: gateCardToResponse(card)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-gate-cards",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/gate-cards",
		Summary:     "List a work item's gate cards, newest first",
		Tags:        []string{"Approvals"},
	}, func(ctx context.Context, input *IDPathInput) (*GateCardListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		cards, err := svc.ListGateCards(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]gateCardResponse, len(cards))
		for i, c := range cards {
			resp[i] = gateCardToResponse(c)
		}
		return &GateCardListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-approvals",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/approvals",
		Summary:     "List approvals for a work item",
		Description: "Every approval and rejection, oldest first, with the signature sent with it. Flow does not verify signatures.",
		Tags:        []string{"Approvals"},
		Responses: map[string]*huma.Response{"200": {
			Description: "Array of workfort.flow.v1.WorkItemApproval as ProtoJSON",
			Content: map[string]*huma.MediaType{"application/json": {Schema: &huma.Schema{
				Type: huma.TypeArray, Items: &huma.Schema{Type: huma.TypeObject}}}},
		}},
	}, func(ctx context.Context, input *IDPathInput) (*ApprovalListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		approvals, err := store.ListApprovals(ctx, input.ID, "")
		if err != nil {
			return nil, mapDomainErr(err)
		}
		body, err := approvalsJSON(approvals)
		if err != nil {
			return nil, err
		}
		return &ApprovalListOutput{ContentType: "application/json", Body: body}, nil
	})
}

// parseUIConfig validates an optional ui_config request value. Flow is
// UI-agnostic: it accepts any JSON object verbatim (or null to clear)
// and never inspects its contents. Returns nil for omitted or null.
func parseUIConfig(raw json.RawMessage) (json.RawMessage, error) {
	if raw == nil || domain.IsJSONNull(raw) {
		return nil, nil
	}
	if !domain.IsJSONObject(raw) {
		return nil, huma.Error422UnprocessableEntity("ui_config must be a JSON object or null")
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, raw); err != nil {
		return nil, huma.Error422UnprocessableEntity("ui_config must be a JSON object or null")
	}
	return buf.Bytes(), nil
}
