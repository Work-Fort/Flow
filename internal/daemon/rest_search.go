// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
)

// SearchWorkItemsInput is the query of GET /v1/items.
type SearchWorkItemsInput struct {
	Q          string `query:"q" doc:"Matches a work item ID (exact or prefix, with or without wi_) or a title substring, case-insensitively. Empty returns the most recently updated items."`
	Limit      int    `query:"limit" default:"15" minimum:"1" maximum:"50" doc:"Maximum number of items"`
	ProjectID  string `query:"project_id" doc:"Only items of this project (ID or key)"`
	InstanceID string `query:"instance_id" doc:"Only items of this instance (ID or key)"`
}

type workItemSearchEntry struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	InstanceID    string    `json:"instance_id"`
	InstanceName  string    `json:"instance_name"`
	ProjectID     string    `json:"project_id,omitempty"`
	CurrentStepID string    `json:"current_step_id"`
	Status        string    `json:"status,omitempty" doc:"Name of the current step"`
	Tone          string    `json:"tone,omitempty" enum:"neutral,info,success,warning,danger"`
	Priority      string    `json:"priority"`
	URL           string    `json:"url"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// SearchWorkItemsOutput is the response of GET /v1/items.
type SearchWorkItemsOutput struct {
	Body struct {
		Items []workItemSearchEntry `json:"items"`
	}
}

func registerWorkItemSearchRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "search-work-items",
		Method:      http.MethodGet,
		Path:        "/v1/items",
		Summary:     "Search work items across the projects the caller may read",
		Description: "Items of instances whose project the caller may not read are never returned. " +
			"An unknown or unreadable project_id or instance_id returns no items.",
		Tags: []string{"WorkItems"},
	}, func(ctx context.Context, input *SearchWorkItemsInput) (*SearchWorkItemsOutput, error) {
		if err := requireIdentity(ctx, authz); err != nil {
			return nil, err
		}
		out := &SearchWorkItemsOutput{}
		out.Body.Items = []workItemSearchEntry{}

		query := strings.TrimSpace(input.Q)
		// No stored ID or title contains NUL, and Postgres rejects it in a query.
		if strings.ContainsRune(query, 0) || strings.ContainsRune(input.ProjectID, 0) ||
			strings.ContainsRune(input.InstanceID, 0) {
			return out, nil
		}

		r := newRefResolver(store, authz)
		instanceIDs, err := r.readableInstances(ctx, "work_item:read",
			projectIDOf(ctx, store, strings.TrimSpace(input.ProjectID)),
			instanceIDOf(ctx, store, strings.TrimSpace(input.InstanceID)))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if len(instanceIDs) == 0 {
			return out, nil
		}

		items, err := store.SearchWorkItems(ctx, domain.WorkItemSearchFilter{
			InstanceIDs: instanceIDs, Query: query, Limit: input.Limit,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		for _, wi := range items {
			entry, err := r.searchEntry(ctx, wi)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			out.Body.Items = append(out.Body.Items, entry)
		}
		return out, nil
	})
}

// readableInstances returns the IDs of the instances whose project the caller
// may read with capability, narrowed to projectID and instanceID when they are
// set. It caches the instances for searchEntry.
func (r *refResolver) readableInstances(ctx context.Context, capability, projectID, instanceID string) ([]string, error) {
	instances, err := r.store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, inst := range instances {
		if instanceID != "" && inst.ID != instanceID {
			continue
		}
		if projectID != "" && inst.ProjectID != projectID {
			continue
		}
		project, err := r.project(ctx, inst.ProjectID)
		if err != nil {
			return nil, err
		}
		err = r.authorize(ctx, capability, project)
		if errors.Is(err, domain.ErrPermissionDenied) {
			continue
		}
		if err != nil {
			return nil, err
		}
		r.instances[inst.ID] = inst
		ids = append(ids, inst.ID)
	}
	return ids, nil
}

func (r *refResolver) searchEntry(ctx context.Context, wi *domain.WorkItem) (workItemSearchEntry, error) {
	inst, err := r.instance(ctx, wi.InstanceID)
	if err != nil {
		return workItemSearchEntry{}, err
	}
	entry := workItemSearchEntry{
		ID:            wi.ID,
		Title:         wi.Title,
		InstanceID:    inst.ID,
		InstanceName:  inst.Name,
		ProjectID:     inst.ProjectID,
		CurrentStepID: wi.CurrentStepID,
		Priority:      string(wi.Priority),
		URL:           workItemURL(wi.ID, inst.ProjectID),
		UpdatedAt:     wi.UpdatedAt,
	}
	tpl, err := r.template(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		return entry, nil
	}
	if err != nil {
		return workItemSearchEntry{}, err
	}
	if step, ok := tpl.steps[wi.CurrentStepID]; ok {
		entry.Status = step.Name
		entry.Tone = tpl.stepTone(step)
	}
	return entry, nil
}
