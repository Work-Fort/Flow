// SPDX-License-Identifier: GPL-2.0-only
package daemon

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// mapDomainErr converts a domain error to a Huma error with the appropriate
// HTTP status code. Returns nil if err is nil.
func mapDomainErr(err error) error {
	if err == nil {
		return nil
	}
	switch {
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
	default:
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
			}
		}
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
	return templateDetailResponse{
		ID: t.ID, Name: t.Name, Description: t.Description, Version: t.Version,
		Steps: steps, Transitions: transitions,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func templateHeaderToResponse(t *domain.WorkflowTemplate) templateResponse {
	return templateResponse{
		ID: t.ID, Name: t.Name, Description: t.Description, Version: t.Version,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
	}
}

func instanceToResponse(i *domain.WorkflowInstance) instanceResponse {
	return instanceResponse{
		ID: i.ID, TemplateID: i.TemplateID, TemplateVersion: i.TemplateVersion,
		TeamID: i.TeamID, ProjectID: i.ProjectID, Name: i.Name, Status: string(i.Status),
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt,
	}
}

func workItemToResponse(w *domain.WorkItem) workItemResponse {
	return workItemResponse{
		ID: w.ID, InstanceID: w.InstanceID, Title: w.Title, Description: w.Description,
		CurrentStepID: w.CurrentStepID, AssignedAgentID: w.AssignedAgentID,
		Priority: string(w.Priority), Fields: w.Fields,
		CreatedAt: w.CreatedAt, UpdatedAt: w.UpdatedAt,
	}
}

func historyToResponse(h *domain.TransitionHistory) historyResponse {
	return historyResponse{
		ID: h.ID, WorkItemID: h.WorkItemID, FromStepID: h.FromStepID, ToStepID: h.ToStepID,
		TransitionID: h.TransitionID, TriggeredBy: h.TriggeredBy, Reason: h.Reason,
		Timestamp: h.Timestamp,
	}
}

func approvalToResponse(a *domain.Approval) approvalResponse {
	return approvalResponse{
		ID: a.ID, WorkItemID: a.WorkItemID, StepID: a.StepID, AgentID: a.AgentID,
		Decision: string(a.Decision), Comment: a.Comment, Timestamp: a.Timestamp,
	}
}

// --- template routes ---

func registerTemplateRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-templates",
		Method:      http.MethodGet,
		Path:        "/v1/templates",
		Summary:     "List workflow templates",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, input *struct{}) (*TemplateListOutput, error) {
		if err := requireAuthz(ctx, authz, "template:read", ""); err != nil {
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
		if err := requireAuthz(ctx, authz, "template:write", ""); err != nil {
			return nil, err
		}
		t := &domain.WorkflowTemplate{
			ID:          NewID("tpl"),
			Name:        input.Body.Name,
			Description: input.Body.Description,
			Version:     1,
		}
		if err := store.CreateTemplate(ctx, t); err != nil {
			return nil, mapDomainErr(err)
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
		if err := requireAuthz(ctx, authz, "template:read", ""); err != nil {
			return nil, err
		}
		t, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &TemplateOutput{Body: templateToResponse(t)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-template",
		Method:      http.MethodPatch,
		Path:        "/v1/templates/{id}",
		Summary:     "Update a workflow template",
		Tags:        []string{"Templates"},
	}, func(ctx context.Context, input *PatchTemplateInput) (*TemplateOutput, error) {
		if err := requireAuthz(ctx, authz, "template:write", ""); err != nil {
			return nil, err
		}
		existing, err := store.GetTemplate(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if input.Body.Name != "" {
			existing.Name = input.Body.Name
		}
		if input.Body.Description != "" {
			existing.Description = input.Body.Description
		}
		if input.Body.Steps != nil {
			existing.Steps = make([]domain.Step, len(input.Body.Steps))
			for i, s := range input.Body.Steps {
				step := domain.Step{
					ID: s.ID, TemplateID: input.ID, Key: s.Key,
					Name: s.Name, Type: domain.StepType(s.Type),
					Position: s.Position,
				}
				if s.Approval != nil {
					step.Approval = &domain.ApprovalConfig{
						Mode:              domain.ApprovalMode(s.Approval.Mode),
						RequiredApprovers: s.Approval.RequiredApprovers,
						ApproverRoleID:    s.Approval.ApproverRoleID,
						RejectionStepID:   s.Approval.RejectionStepID,
					}
				}
				existing.Steps[i] = step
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
		if err := store.UpdateTemplate(ctx, existing); err != nil {
			return nil, mapDomainErr(err)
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
	}, func(ctx context.Context, input *IDPathInput) (*struct{}, error) {
		if err := requireAuthz(ctx, authz, "template:write", ""); err != nil {
			return nil, err
		}
		if err := store.DeleteTemplate(ctx, input.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})
}

// --- instance routes ---

func registerInstanceRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "list-instances",
		Method:      http.MethodGet,
		Path:        "/v1/instances",
		Summary:     "List workflow instances",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *ListInstancesInput) (*InstanceListOutput, error) {
		if err := requireAuthz(ctx, authz, "instance:read", ""); err != nil {
			return nil, err
		}
		instances, err := store.ListInstances(ctx, input.TeamID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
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
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveProjectName(ctx, input.Body.ProjectID)); err != nil {
			return nil, err
		}
		// Snapshot template version
		tmpl, err := store.GetTemplate(ctx, input.Body.TemplateID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		inst := &domain.WorkflowInstance{
			ID:              NewID("ins"),
			TemplateID:      input.Body.TemplateID,
			TemplateVersion: tmpl.Version,
			TeamID:          input.Body.TeamID,
			ProjectID:       input.Body.ProjectID,
			Name:            input.Body.Name,
			Status:          domain.InstanceStatusActive,
		}
		if err := store.CreateInstance(ctx, inst); err != nil {
			return nil, mapDomainErr(err)
		}
		created, err := store.GetInstance(ctx, inst.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &InstanceOutput{Body: instanceToResponse(created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-instance",
		Method:      http.MethodGet,
		Path:        "/v1/instances/{id}",
		Summary:     "Get a workflow instance",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *IDPathInput) (*InstanceOutput, error) {
		if err := requireAuthz(ctx, authz, "instance:read", authz.ResolveInstanceProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		inst, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &InstanceOutput{Body: instanceToResponse(inst)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-instance",
		Method:      http.MethodPatch,
		Path:        "/v1/instances/{id}",
		Summary:     "Update a workflow instance",
		Tags:        []string{"Instances"},
	}, func(ctx context.Context, input *PatchInstanceInput) (*InstanceOutput, error) {
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveInstanceProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		existing, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if input.Body.Name != "" {
			existing.Name = input.Body.Name
		}
		if input.Body.Status != "" {
			existing.Status = domain.InstanceStatus(input.Body.Status)
		}
		if err := store.UpdateInstance(ctx, existing); err != nil {
			return nil, mapDomainErr(err)
		}
		updated, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &InstanceOutput{Body: instanceToResponse(updated)}, nil
	})
}

// --- work item routes ---

func registerWorkItemRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-work-item",
		Method:        http.MethodPost,
		Path:          "/v1/instances/{id}/items",
		Summary:       "Create a work item",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"WorkItems"},
	}, func(ctx context.Context, input *CreateWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:write", authz.ResolveInstanceProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		// Verify instance exists
		inst, err := store.GetInstance(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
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

		w := &domain.WorkItem{
			ID:              NewID("wi"),
			InstanceID:      input.ID,
			Title:           input.Body.Title,
			Description:     input.Body.Description,
			CurrentStepID:   firstStep.ID,
			AssignedAgentID: input.Body.AssignedAgentID,
			Priority:        priority,
		}
		if err := store.CreateWorkItem(ctx, w); err != nil {
			return nil, mapDomainErr(err)
		}
		created, err := store.GetWorkItem(ctx, w.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(created)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-work-items",
		Method:      http.MethodGet,
		Path:        "/v1/instances/{id}/items",
		Summary:     "List work items for an instance",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *ListWorkItemsInput) (*WorkItemListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		items, err := store.ListWorkItems(ctx, input.ID, input.StepID, input.AgentID, domain.Priority(input.Priority))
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
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		w, err := store.GetWorkItem(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(w)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-work-item",
		Method:      http.MethodPatch,
		Path:        "/v1/items/{id}",
		Summary:     "Update a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *PatchWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:write", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		existing, err := store.GetWorkItem(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if input.Body.Title != "" {
			existing.Title = input.Body.Title
		}
		if input.Body.Description != "" {
			existing.Description = input.Body.Description
		}
		if input.Body.AssignedAgentID != nil {
			existing.AssignedAgentID = *input.Body.AssignedAgentID
		}
		if input.Body.Fields != nil {
			existing.Fields = input.Body.Fields
		}
		if err := store.UpdateWorkItem(ctx, existing); err != nil {
			return nil, mapDomainErr(err)
		}
		updated, err := store.GetWorkItem(ctx, input.ID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-work-item-history",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/history",
		Summary:     "Get transition history for a work item",
		Tags:        []string{"WorkItems"},
	}, func(ctx context.Context, input *IDPathInput) (*WorkItemHistoryOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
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
}

// --- transition routes ---

func registerTransitionRoutes(api huma.API, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "transition-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/transition",
		Summary:     "Transition a work item to a new step",
		Tags:        []string{"Transitions"},
	}, func(ctx context.Context, input *TransitionWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:write", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		updated, err := svc.TransitionItem(ctx, workflow.TransitionRequest{
			WorkItemID:   input.ID,
			TransitionID: input.Body.TransitionID,
			ActorAgentID: input.Body.ActorAgentID,
			ActorRoleID:  input.Body.ActorRoleID,
			Reason:       input.Body.Reason,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})
}

// --- approval routes ---

func registerApprovalRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "approve-work-item",
		Method:      http.MethodPost,
		Path:        "/v1/items/{id}/approve",
		Summary:     "Approve a work item at a gate step",
		Tags:        []string{"Approvals"},
	}, func(ctx context.Context, input *ApproveWorkItemInput) (*WorkItemOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:write", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		updated, err := svc.ApproveItem(ctx, workflow.ApproveRequest{
			WorkItemID: input.ID,
			AgentID:    input.Body.AgentID,
			Comment:    input.Body.Comment,
		})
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
		if err := requireAuthz(ctx, authz, "work_item:write", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		updated, err := svc.RejectItem(ctx, workflow.RejectRequest{
			WorkItemID: input.ID,
			AgentID:    input.Body.AgentID,
			Comment:    input.Body.Comment,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &WorkItemOutput{Body: workItemToResponse(updated)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-approvals",
		Method:      http.MethodGet,
		Path:        "/v1/items/{id}/approvals",
		Summary:     "List approvals for a work item",
		Tags:        []string{"Approvals"},
	}, func(ctx context.Context, input *IDPathInput) (*ApprovalListOutput, error) {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProjectName(ctx, input.ID)); err != nil {
			return nil, err
		}
		approvals, err := store.ListApprovals(ctx, input.ID, "")
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]approvalResponse, len(approvals))
		for i, a := range approvals {
			resp[i] = approvalToResponse(a)
		}
		return &ApprovalListOutput{Body: resp}, nil
	})
}
