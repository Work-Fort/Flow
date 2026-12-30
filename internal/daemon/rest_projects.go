// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

func registerProjectRoutes(api huma.API, store domain.Store, botKeysDir string, chat domain.ChatProvider, createChannels bool, authz *AuthzService) {
	guard := newConfigGuard(store, authz)
	huma.Register(api, huma.Operation{
		OperationID: "list-projects",
		Method:      http.MethodGet,
		Path:        "/v1/projects",
		Summary:     "List projects",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *struct{}) (*ProjectListOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		projects, err := store.ListProjects(ctx)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		// Show only the projects the caller may read; others stay hidden.
		resp := make([]projectResponse, 0, len(projects))
		for _, p := range projects {
			if requireAuthz(ctx, authz, "project:read", policy.RefOf(p)) == nil {
				resp = append(resp, projectToResponse(p))
			}
		}
		return &ProjectListOutput{Body: resp}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "create-project",
		Method:        http.MethodPost,
		Path:          "/v1/projects",
		Summary:       "Create a project",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Projects"},
	}, func(ctx context.Context, input *CreateProjectInput) (*ProjectOutput, error) {
		if err := requireAuthz(ctx, authz, "project:write", policy.ProjectRef{}); err != nil {
			return nil, err
		}
		if err := guard.create(ctx, input.ConfigApply, domain.ConfigKindProject); err != nil {
			return nil, err
		}
		if err := checkProjectName(input.Body.Name); err != nil {
			return nil, err
		}
		if err := validKeyOrEmpty(input.Body.Key); err != nil {
			return nil, mapDomainErr(err)
		}
		vocID := vocabularyIDOf(ctx, store, input.Body.VocabularyID)
		if vocID == "" {
			sdlc, err := store.GetVocabularyByName(ctx, "sdlc")
			if err != nil {
				return nil, huma.NewError(http.StatusUnprocessableEntity, "SDLC vocabulary seed missing; seed vocabularies first")
			}
			vocID = sdlc.ID
		}
		p := &domain.Project{
			ID:            NewID("prj"),
			Key:           input.Body.Key,
			Name:          input.Body.Name,
			Description:   input.Body.Description,
			TemplateID:    templateIDOf(ctx, store, input.Body.TemplateID),
			ChannelName:   input.Body.ChannelName,
			VocabularyID:  vocID,
			RetentionDays: input.Body.RetentionDays,
		}
		if err := store.CreateProject(ctx, p); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindProject, p.ID); err != nil {
			return nil, err
		}
		// Auto-provision Sharkfin channel after the project row commits,
		// unless all project messages go to one shared channel.
		if chat != nil && createChannels && !input.Body.ChannelAlreadyExists {
			if err := chat.CreateChannel(ctx, input.Body.ChannelName, true); err != nil && !errors.Is(err, domain.ErrAlreadyExists) {
				log.Warn("sharkfin channel create failed; project committed, channel skipped",
					"project", p.ID, "channel", input.Body.ChannelName, "err", err)
				_ = store.RecordAuditEvent(ctx, &domain.AuditEvent{
					Type:    domain.AuditEventProjectChannelCreateFailed,
					Project: p.Name,
				})
			}
		}
		created, err := store.GetProject(ctx, p.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &ProjectOutput{Body: projectToResponse(created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-project",
		Method:      http.MethodGet,
		Path:        "/v1/projects/{id}",
		Summary:     "Get a project",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *IDPathInput) (*ProjectOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "project:read", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		p, err := store.GetProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &ProjectOutput{Body: projectToResponse(p)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-project",
		Method:      http.MethodPatch,
		Path:        "/v1/projects/{id}",
		Summary:     "Update a project",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *PatchProjectInput) (*ProjectOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "project:write", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		existing, err := store.GetProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindProject, existing.ID, existing.Key); err != nil {
			return nil, err
		}
		if input.Body.Name != "" && input.Body.Name != existing.Name {
			if err := checkProjectName(input.Body.Name); err != nil {
				return nil, err
			}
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
		if input.Body.TemplateID != "" {
			existing.TemplateID = templateIDOf(ctx, store, input.Body.TemplateID)
		}
		if input.Body.ChannelName != "" {
			existing.ChannelName = input.Body.ChannelName
		}
		if input.Body.VocabularyID != "" {
			existing.VocabularyID = vocabularyIDOf(ctx, store, input.Body.VocabularyID)
		}
		if input.Body.RetentionDays != nil {
			existing.RetentionDays = input.Body.RetentionDays
		}
		if input.Body.ClearRetentionDays {
			existing.RetentionDays = nil
		}
		if input.Body.ClearDescription {
			existing.Description = ""
		}
		if input.Body.ClearTemplateID {
			existing.TemplateID = ""
		}
		if err := store.UpdateProject(ctx, existing); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, input.ConfigApply, domain.ConfigKindProject, existing.ID); err != nil {
			return nil, err
		}
		updated, err := store.GetProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &ProjectOutput{Body: projectToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-project",
		Method:        http.MethodDelete,
		Path:          "/v1/projects/{id}",
		Summary:       "Delete a project",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Projects"},
	}, func(ctx context.Context, input *DeleteObjectInput) (*struct{}, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "project:write", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		if err := guard.edit(ctx, input.ConfigApply, domain.ConfigKindProject, input.ID, input.ID); err != nil {
			return nil, err
		}
		// This takes the project's instances out of it.
		instances, err := store.ListInstancesByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		for _, inst := range instances {
			if err := authz.GuardProtected(ctx, domain.ConfigKindInstance, inst.Key, inst.Protected, nil); err != nil {
				return nil, mapDomainErr(err)
			}
		}
		if err := store.DeleteProject(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		guard.deleted(ctx, domain.ConfigKindProject, input.ID)
		return nil, nil
	})

	// Per-project instance list
	huma.Register(api, huma.Operation{
		OperationID: "list-instances-by-project",
		Method:      http.MethodGet,
		Path:        "/v1/projects/{id}/instances",
		Summary:     "List workflow instances bound to a project",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *IDPathInput) (*ProjectInstanceListOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		instances, err := authz.projectInstances(ctx, store, policy.CapInstanceRead, input.ID)
		if err != nil {
			return nil, projectListErr(err)
		}
		if _, err := store.GetProject(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]instanceResponse, len(instances))
		for i, inst := range instances {
			resp[i] = instanceToResponse(inst)
		}
		return &ProjectInstanceListOutput{Body: resp}, nil
	})

	// Per-project work-item list
	huma.Register(api, huma.Operation{
		OperationID: "list-work-items-by-project",
		Method:      http.MethodGet,
		Path:        "/v1/projects/{id}/work-items",
		Summary:     "List work items for all instances bound to a project",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *IDPathInput) (*ProjectWorkItemListOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		instances, err := authz.projectInstances(ctx, store, policy.CapWorkItemRead, input.ID)
		if err != nil {
			return nil, projectListErr(err)
		}
		if _, err := store.GetProject(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		items, err := store.ListWorkItemsByProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		readable := make(map[string]bool, len(instances))
		for _, inst := range instances {
			readable[inst.ID] = true
		}
		resp := make([]workItemResponse, 0, len(items))
		for _, w := range items {
			if readable[w.InstanceID] {
				resp = append(resp, workItemToResponse(w))
			}
		}
		return &ProjectWorkItemListOutput{Body: resp}, nil
	})

	// Per-project audit endpoint
	huma.Register(api, huma.Operation{
		OperationID: "get-project-audit",
		Method:      http.MethodGet,
		Path:        "/v1/projects/{id}/audit",
		Summary:     "Get audit events for a project",
		Tags:        []string{"Projects"},
	}, func(ctx context.Context, input *IDPathInput) (*ProjectAuditOutput, error) {
		input.ID = projectIDOf(ctx, store, input.ID)
		if err := requireAuthz(ctx, authz, "audit:read", authz.ResolveProject(ctx, input.ID)); err != nil {
			return nil, err
		}
		p, err := store.GetProject(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		events, err := store.ListAuditEventsByProject(ctx, p.Name)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]auditEventResponse, len(events))
		for i, e := range events {
			resp[i] = auditEventResponse{
				ID:         e.ID,
				OccurredAt: e.OccurredAt,
				Type:       string(e.Type),
				AgentID:    e.AgentID,
				AgentName:  e.AgentName,
				WorkflowID: e.WorkflowID,
				Role:       e.Role,
				Project:    e.Project,
			}
		}
		var out ProjectAuditOutput
		out.Body.Events = resp
		return &out, nil
	})
}

// checkProjectName refuses a name that a policy rule would read as an ID.
func checkProjectName(name string) error {
	if strings.HasPrefix(name, policy.AgentTargetPrefix) {
		return huma.NewError(http.StatusUnprocessableEntity,
			fmt.Sprintf("project names must not start with %q: policy rules read that as an agent", policy.AgentTargetPrefix))
	}
	if strings.HasPrefix(name, policy.TeamTargetPrefix) {
		return huma.NewError(http.StatusUnprocessableEntity,
			fmt.Sprintf("project names must not start with %q: policy rules read that as a team", policy.TeamTargetPrefix))
	}
	if domain.LooksLikeProjectID(name) {
		return huma.NewError(http.StatusUnprocessableEntity,
			fmt.Sprintf("project name %q looks like a project ID; names must not start with %q", name, domain.ProjectIDPrefix))
	}
	return nil
}

func projectToResponse(p *domain.Project) projectResponse {
	return projectResponse{
		ID:            p.ID,
		Key:           p.Key,
		Name:          p.Name,
		Description:   p.Description,
		TemplateID:    p.TemplateID,
		ChannelName:   p.ChannelName,
		VocabularyID:  p.VocabularyID,
		RetentionDays: p.RetentionDays,
		CreatedAt:     p.CreatedAt,
		UpdatedAt:     p.UpdatedAt,
	}
}

func botToResponse(b *domain.Bot) botResponse {
	roles := b.HiveRoleAssignments
	if roles == nil {
		roles = []string{}
	}
	return botResponse{
		ID:                  b.ID,
		ProjectID:           b.ProjectID,
		APIKeyID:            b.APIKeyID,
		HiveRoleAssignments: roles,
		CreatedAt:           b.CreatedAt,
		UpdatedAt:           b.UpdatedAt,
	}
}

// projectListErr is a refused or failed projectInstances as a Huma error.
func projectListErr(err error) error {
	if errors.Is(err, domain.ErrPermissionDenied) {
		return huma.NewError(http.StatusForbidden, err.Error())
	}
	return mapDomainErr(err)
}
