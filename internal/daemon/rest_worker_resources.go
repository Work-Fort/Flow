// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

type workerResourceOwnerIO struct {
	Kind string `json:"kind" enum:"instance,project" doc:"instance, or project for all instances of a project"`
	ID   string `json:"id" minLength:"1" doc:"Instance or project ID; requests may use the key"`
}

type workerResourceResponse struct {
	Kind      string                  `json:"kind" doc:"share or drive"`
	Name      string                  `json:"name"`
	Owners    []workerResourceOwnerIO `json:"owners" doc:"Empty: imported and not assigned yet, so no worker in scope may use it"`
	UpdatedBy string                  `json:"updated_by"`
	UpdatedAt time.Time               `json:"updated_at"`
}

type workerResourceUnchecked struct {
	InstanceID string `json:"instance_id"`
	Reason     string `json:"reason"`
}

type workerResourceCheckResponse struct {
	Refused   []workflow.WorkerResourceUse `json:"refused" doc:"What workers would use and may not"`
	Implicit  []workflow.WorkerResourceUse `json:"implicit" doc:"Credential shares without an owner that workers may use because Hive names them for a routing candidate and the routing agent is in the Hive team that owns the instance's project"`
	Shared    []workerResourceResponse     `json:"shared" doc:"Resources with several owners"`
	Unowned   []workerResourceResponse     `json:"unowned" doc:"Imported resources that nobody owns yet"`
	Unchecked []workerResourceUnchecked    `json:"unchecked" doc:"What could not be checked, for example because Hive did not answer"`
}

type (
	workerResourceListInput struct {
		Kind string `query:"kind" enum:"share,drive" doc:"Only shares or only drives"`
	}
	workerResourceListOutput struct {
		Body []workerResourceResponse
	}
	setWorkerResourceInput struct {
		Body struct {
			Kind   string                  `json:"kind" enum:"share,drive"`
			Name   string                  `json:"name" minLength:"1" doc:"Name in Nexus, not an ID. share:<parent>/* (every account folder) and <parent>/<account> are share names, too"`
			Owners []workerResourceOwnerIO `json:"owners" doc:"Replaces all owners; empty removes the record"`
		}
	}
	workerResourceOutput      struct{ Body workerResourceResponse }
	workerResourceCheckOutput struct{ Body workerResourceCheckResponse }
)

func workerResourceToResponse(r *domain.WorkerResource) workerResourceResponse {
	out := workerResourceResponse{Kind: string(r.Kind), Name: r.Name, Owners: []workerResourceOwnerIO{}, UpdatedBy: r.UpdatedBy, UpdatedAt: r.UpdatedAt}
	for _, o := range r.Owners {
		out.Owners = append(out.Owners, workerResourceOwnerIO{Kind: string(o.Kind), ID: o.ID})
	}
	return out
}

// readableWorkerResources returns the resources with an owner in a project that
// the caller may read, and only those owners. A caller who may read every
// instance also gets the resources without owners.
func readableWorkerResources(ctx context.Context, svc *workflow.Service, authz *AuthzService, kind string) ([]workerResourceResponse, error) {
	if err := authz.RequireIdentity(ctx); err != nil {
		return nil, err
	}
	list, err := svc.ListWorkerResources(ctx)
	if err != nil {
		return nil, err
	}
	all := authz.Authorize(ctx, "instance:read", policy.ProjectRef{}) == nil
	readable := map[domain.WorkerResourceOwner]bool{}
	mayRead := func(o domain.WorkerResourceOwner) bool {
		ok, seen := readable[o]
		if !seen {
			target := authz.ResolveProject(ctx, o.ID)
			if o.Kind == domain.WorkerResourceOwnerInstance {
				target = authz.ResolveInstanceProject(ctx, o.ID)
			}
			ok = authz.Authorize(ctx, "instance:read", target) == nil
			readable[o] = ok
		}
		return ok
	}
	out := []workerResourceResponse{}
	for _, r := range list {
		if kind != "" && string(r.Kind) != kind {
			continue
		}
		if !all {
			r.Owners = slices.DeleteFunc(r.Owners, func(o domain.WorkerResourceOwner) bool { return !mayRead(o) })
			if len(r.Owners) == 0 {
				continue
			}
		}
		out = append(out, workerResourceToResponse(r))
	}
	return out, nil
}

func setWorkerResource(ctx context.Context, store domain.Store, svc *workflow.Service, authz *AuthzService, kind, name string, owners []workerResourceOwnerIO) (workerResourceResponse, error) {
	if err := authz.Authorize(ctx, policy.CapPolicyOperate, policy.ProjectRef{}); err != nil {
		return workerResourceResponse{}, err
	}
	list := make([]domain.WorkerResourceOwner, 0, len(owners))
	for _, o := range owners {
		owner := domain.WorkerResourceOwner{Kind: domain.WorkerResourceOwnerKind(o.Kind), ID: o.ID}
		switch owner.Kind {
		case domain.WorkerResourceOwnerInstance:
			owner.ID = instanceIDOf(ctx, store, o.ID)
		case domain.WorkerResourceOwnerProject:
			owner.ID = projectIDOf(ctx, store, o.ID)
		}
		list = append(list, owner)
	}
	r, err := svc.SetWorkerResourceOwners(ctx, domain.WorkerResourceRef{Kind: domain.WorkerResourceKind(kind), Name: name}, list, resolveActorFromContext(ctx, ""))
	if err != nil {
		return workerResourceResponse{}, err
	}
	return workerResourceToResponse(r), nil
}

func checkWorkerResources(ctx context.Context, store domain.Store, svc *workflow.Service, authz *AuthzService) (*workerResourceCheckResponse, error) {
	resources, err := readableWorkerResources(ctx, svc, authz, "")
	if err != nil {
		return nil, err
	}
	instances, err := store.ListInstances(ctx, "")
	if err != nil {
		return nil, err
	}
	report, err := svc.CheckWorkerResources(ctx, authz.ReadableInstances(ctx, "instance:read", instances))
	if err != nil {
		return nil, err
	}
	out := &workerResourceCheckResponse{Refused: report.Refused, Implicit: report.Implicit, Shared: []workerResourceResponse{}, Unowned: []workerResourceResponse{}, Unchecked: []workerResourceUnchecked{}}
	for _, r := range resources {
		switch {
		case len(r.Owners) == 0:
			out.Unowned = append(out.Unowned, r)
		case len(r.Owners) > 1:
			out.Shared = append(out.Shared, r)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(report.Unchecked)) {
		out.Unchecked = append(out.Unchecked, workerResourceUnchecked{InstanceID: id, Reason: report.Unchecked[id]})
	}
	return out, nil
}

// checkResourceScope checks a keep_resources_in_scope that is about to be saved.
// Turning it off gives the workers every share and drive, so it needs the
// capability that assigning them needs. prev is nil for a new instance.
func checkResourceScope(ctx context.Context, svc *workflow.Service, authz *AuthzService, inst, prev *domain.WorkflowInstance) error {
	if err := svc.CheckInstanceResourceScope(inst.IntegrationConfigs); err != nil {
		return mapAgentProviderErr(err)
	}
	if !svc.LeavesResourceScope(inst, prev) {
		return nil
	}
	err := authz.Authorize(ctx, policy.CapPolicyOperate, policy.ProjectRef{})
	if errors.Is(err, domain.ErrPermissionDenied) {
		return huma.NewError(http.StatusForbidden, fmt.Sprintf("turning keep_resources_in_scope off needs %s: %v", policy.CapPolicyOperate, err))
	}
	return mapDomainErr(err)
}

func registerWorkerResourceRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	const path = "/v1/worker-resources"
	op := func(id, method, path, summary, description string) huma.Operation {
		return huma.Operation{OperationID: id, Method: method, Path: path, Summary: summary, Description: description, Tags: []string{"Worker resources"}}
	}

	huma.Register(api, op("list-worker-resources", http.MethodGet, path, "List who owns which Nexus share or drive",
		"Needs instance:read. Only owners in projects that the caller may read are shown; resources without owners need instance:read on every project."),
		func(ctx context.Context, in *workerResourceListInput) (*workerResourceListOutput, error) {
			list, err := readableWorkerResources(ctx, svc, authz, in.Kind)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			return &workerResourceListOutput{Body: list}, nil
		})

	huma.Register(api, op("set-worker-resource", http.MethodPut, path, "Replace the owners of a Nexus share or drive",
		"Needs policy:operate. Workers may only use what their instance or its project owns, unless the instance's runtime config has keep_resources_in_scope false. Applies to workers started afterwards."),
		func(ctx context.Context, in *setWorkerResourceInput) (*workerResourceOutput, error) {
			r, err := setWorkerResource(ctx, store, svc, authz, in.Body.Kind, in.Body.Name, in.Body.Owners)
			if err != nil {
				return nil, mapAgentProviderErr(err)
			}
			return &workerResourceOutput{Body: r}, nil
		})

	huma.Register(api, op("check-worker-resources", http.MethodGet, path+"/check", "List what workers would be refused",
		"Checks the configs and open items of the instances that the caller may read, and the credential shares of their routing candidates. Also lists the credential shares that are allowed only because Hive names them for a candidate and the routing agent is in the project's Hive team, and resources with several owners or none."),
		func(ctx context.Context, _ *struct{}) (*workerResourceCheckOutput, error) {
			out, err := checkWorkerResources(ctx, store, svc, authz)
			if err != nil {
				return nil, mapDomainErr(err)
			}
			return &workerResourceCheckOutput{Body: *out}, nil
		})
}
