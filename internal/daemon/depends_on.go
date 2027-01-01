// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// dependsOnWarning answers a depends_on key in fields, which people take for a
// dependency. Flow links the items it names instead of storing it.
const dependsOnWarning = "fields.depends_on is not stored: Flow linked the items it names as blocked_by; use depends_on (--depends-on) instead"

// dependsOnWarnings returns the warning if fields named dependencies.
func dependsOnWarnings(fromFields []string) []string {
	if len(fromFields) == 0 {
		return nil
	}
	return []string{dependsOnWarning}
}

// checkDependencies refuses dependencies that don't exist or that the caller
// may not read.
func checkDependencies(ctx context.Context, store domain.Store, authz *AuthzService, ids []string) error {
	for _, id := range ids {
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, id)); err != nil {
			return err
		}
		if _, err := store.GetWorkItem(ctx, id); errors.Is(err, domain.ErrNotFound) {
			return huma.Error422UnprocessableEntity(fmt.Sprintf("depends_on: no work item %q", id))
		} else if err != nil {
			return mapDomainErr(err)
		}
	}
	return nil
}

// newItemDependencies returns a new item's fields without a depends_on key,
// the items it depends on, and warnings about that key.
func newItemDependencies(ctx context.Context, store domain.Store, authz *AuthzService, fields json.RawMessage, dependsOn []string) (json.RawMessage, []string, []string, error) {
	fields, named, err := domain.TakeDependsOn(fields)
	if err != nil {
		return nil, nil, nil, huma.Error422UnprocessableEntity(err.Error())
	}
	ids := domain.SplitItemIDs(append(append([]string{}, dependsOn...), named...))
	if err := checkDependencies(ctx, store, authz, ids); err != nil {
		return nil, nil, nil, err
	}
	return fields, ids, dependsOnWarnings(named), nil
}

// patchWorkItem applies a client's patch, for a caller who may write the item.
// A depends_on key in its fields becomes links.
func patchWorkItem(ctx context.Context, store domain.Store, svc *workflow.Service, authz *AuthzService, id string, patch *domain.WorkItemPatch) (*domain.WorkItem, []string, error) {
	var named []string
	var err error
	if patch.Fields != nil {
		if patch.Fields, named, err = domain.TakeDependsOn(patch.Fields); err != nil {
			return nil, nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	if raw, ok := patch.FieldsPatch[domain.DependsOnField]; ok {
		ids, err := domain.ParseDependsOn(raw)
		if err != nil {
			return nil, nil, huma.Error422UnprocessableEntity(err.Error())
		}
		named = append(named, ids...)
		// Also removes a key stored before Flow took it for links.
		patch.FieldsPatch[domain.DependsOnField] = json.RawMessage("null")
	}
	patch.DependsOn = domain.SplitItemIDs(append(append([]string{}, patch.DependsOn...), named...))
	patch.RemoveDependsOn = domain.SplitItemIDs(patch.RemoveDependsOn)
	if err := patch.Validate(); err != nil {
		return nil, nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if err := checkDependencies(ctx, store, authz, patch.DependsOn); err != nil {
		return nil, nil, err
	}
	for _, dep := range patch.RemoveDependsOn {
		// A link to an item that is gone only has this item left to protect.
		if _, err := store.GetWorkItem(ctx, dep); errors.Is(err, domain.ErrNotFound) {
			continue
		} else if err != nil {
			return nil, nil, mapDomainErr(err)
		}
		if err := requireAuthz(ctx, authz, "work_item:read", authz.ResolveWorkItemProject(ctx, dep)); err != nil {
			return nil, nil, err
		}
	}
	fields := patch.Fields
	if patch.FieldsPatch != nil {
		if fields, err = domain.MergeFields(nil, patch.FieldsPatch); err != nil {
			return nil, nil, huma.Error422UnprocessableEntity(err.Error())
		}
	}
	if err := svc.CheckItemAgentProvider(ctx, fields); err != nil {
		return nil, nil, mapAgentProviderErr(err)
	}
	if callerID(ctx) != "" {
		if err := svc.CheckRequesterKept(ctx, id, patch); err != nil {
			return nil, nil, mapDomainErr(err)
		}
	}
	// Dropping an approval that is still open takes someone who may give it.
	caller := linkCaller(ctx, svc)
	waived, err := svc.AuthorizeUnlink(ctx, id, patch.RemoveDependsOn, caller)
	if err != nil {
		return nil, nil, mapDomainErr(err)
	}
	updated, err := svc.EditWorkItem(ctx, id, patch, resolveActorFromContext(ctx, ""))
	if errors.Is(err, domain.ErrValidation) {
		return nil, nil, huma.Error422UnprocessableEntity(err.Error())
	}
	if err != nil {
		return nil, nil, mapDomainErr(err)
	}
	svc.AuditUnlinked(ctx, id, waived, caller)
	return updated, dependsOnWarnings(named), nil
}
