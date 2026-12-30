// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// planInstanceMove puts inst in the given team and project (ID or key; empty:
// no project), of which nil stays as it is. A new project needs instance:write
// on it, as creating the instance there does; the caller has checked the old one.
func planInstanceMove(ctx context.Context, store domain.Store, authz *AuthzService, inst *domain.WorkflowInstance, teamID, projectID *string) error {
	mv := domain.InstanceMove{FromTeamID: inst.TeamID, FromProjectID: inst.ProjectID, TeamID: inst.TeamID, ProjectID: inst.ProjectID}
	if teamID != nil {
		if mv.TeamID = strings.TrimSpace(*teamID); mv.TeamID == "" {
			return huma.NewError(http.StatusBadRequest, "team_id must not be empty: an instance always has a team")
		}
	}
	if projectID != nil {
		mv.ProjectID = projectIDOf(ctx, store, strings.TrimSpace(*projectID))
	}
	if mv.ProjectID != mv.FromProjectID {
		if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveProject(ctx, mv.ProjectID)); err != nil {
			return err
		}
		if mv.ProjectID != "" {
			if _, err := store.GetProject(ctx, mv.ProjectID); errors.Is(err, domain.ErrNotFound) {
				return huma.NewError(http.StatusBadRequest, fmt.Sprintf("project %q does not exist", *projectID))
			} else if err != nil {
				return mapDomainErr(err)
			}
		}
	}
	if mv.TeamID == mv.FromTeamID && mv.ProjectID == mv.FromProjectID {
		return nil
	}
	inst.TeamID, inst.ProjectID, inst.Move = mv.TeamID, mv.ProjectID, &mv
	return nil
}

// mapInstanceUpdateErr is mapDomainErr, with the items that block a move as
// error details. Callers without work_item:read only get their number.
func mapInstanceUpdateErr(ctx context.Context, authz *AuthzService, err error) error {
	var blocked *domain.MoveBlockedError
	if !errors.As(err, &blocked) {
		return mapDomainErr(err)
	}
	if requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, blocked.InstanceID)) != nil {
		return huma.NewError(http.StatusConflict, blocked.Summary())
	}
	details := make([]error, len(blocked.Items))
	for i, b := range blocked.Items {
		details[i] = &huma.ErrorDetail{Message: b.String(),
			Value: map[string]string{"item_id": b.ItemID, "milestone_id": b.MilestoneID, "milestone_key": b.MilestoneKey}}
	}
	return huma.NewError(http.StatusConflict, blocked.Error(), details...)
}

// moveInstance moves an instance and nothing else, for MCP. REST moves it
// together with its other changes.
func moveInstance(ctx context.Context, store domain.Store, svc *workflow.Service, authz *AuthzService, id string, teamID, projectID *string) (*domain.WorkflowInstance, error) {
	id = instanceIDOf(ctx, store, id)
	if err := requireAuthz(ctx, authz, "instance:write", authz.ResolveInstanceProject(ctx, id)); err != nil {
		return nil, err
	}
	inst, err := store.GetInstance(ctx, id)
	if err != nil {
		return nil, mapDomainErr(err)
	}
	if err := newConfigGuard(store, authz).edit(ctx, false, domain.ConfigKindInstance, inst.ID, inst.Key); err != nil {
		return nil, err
	}
	if err := authz.GuardProtected(ctx, domain.ConfigKindInstance, inst.Key, inst.Protected, nil); err != nil {
		return nil, mapDomainErr(err)
	}
	if err := planInstanceMove(ctx, store, authz, inst, teamID, projectID); err != nil {
		return nil, err
	}
	if inst.Move == nil {
		return inst, nil
	}
	defer svc.AdmitNexusUse()()
	if err := svc.CheckInstanceNexusURLs(inst, inst.IntegrationConfigs); err != nil {
		return nil, mapAgentProviderErr(err)
	}
	inst.Rules, inst.AcceptsItemsFrom, inst.IntegrationConfigs = nil, nil, nil // unchanged
	if err := store.UpdateInstance(ctx, inst); err != nil {
		return nil, mapInstanceUpdateErr(ctx, authz, err)
	}
	svc.RecordInstanceMove(ctx, inst, resolveActorFromContext(ctx, ""))
	moved, err := store.GetInstance(ctx, id)
	if err != nil {
		return nil, mapDomainErr(err)
	}
	return moved, nil
}
