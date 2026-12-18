// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// ConfigApplyHeader marks a write as made by "flow config apply" (pkg/config
// Apply): the object it creates or updates is marked as deployed from config
// files. Sending it needs policy:operate, so nobody else can set (or spoof)
// that provenance.
const ConfigApplyHeader = "X-Flow-Config-Apply"

// ConfigApplyParam is embedded in the inputs of writes to the objects config
// files declare (projects, vocabularies, templates and instances).
type ConfigApplyParam struct {
	ConfigApply bool `header:"X-Flow-Config-Apply" doc:"Set by 'flow config apply': marks the object as deployed from config files. Needs policy:operate."`
}

// DeleteObjectInput is the input of deletes of declared objects.
type DeleteObjectInput struct {
	ID string `path:"id" doc:"ID or key"`
	ConfigApplyParam
}

// configGuard enforces the hand-edit rule for objects deployed from config
// files (design: docs/2026-12-16-rules-and-config-as-code-design.md, "Hand
// edits"): such objects may still be changed through the API, UI, CLI and
// MCP, but only by admins (policy:operate, which policy:super_admin
// implies). While no policy is active every caller may, as with every other
// check.
type configGuard struct {
	store domain.ConfigDeploymentStore
	authz *AuthzService
}

func newConfigGuard(store domain.ConfigDeploymentStore, authz *AuthzService) configGuard {
	return configGuard{store: store, authz: authz}
}

func (g configGuard) requireOperate(ctx context.Context, msg string) error {
	if g.authz == nil {
		return nil
	}
	err := g.authz.Authorize(ctx, policy.CapPolicyOperate, policy.ProjectRef{})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, domain.ErrPermissionDenied):
		return huma.NewError(http.StatusForbidden, msg+": "+err.Error())
	default:
		return mapDomainErr(err)
	}
}

// create checks a create: one made by config apply needs policy:operate.
func (g configGuard) create(ctx context.Context, apply bool, kind domain.ConfigKind) error {
	if !apply {
		return nil
	}
	return g.requireOperate(ctx, fmt.Sprintf("deploying a %s from config files needs %s", kind, policy.CapPolicyOperate))
}

// edit checks an update or delete of the object with id (named ref in
// messages). Config apply needs policy:operate; so does a hand edit of an
// object deployed from config files.
func (g configGuard) edit(ctx context.Context, apply bool, kind domain.ConfigKind, id, ref string) error {
	if apply {
		return g.create(ctx, apply, kind)
	}
	if g.store == nil || g.authz == nil || !g.authz.PolicyActive() {
		return nil
	}
	deployed, err := g.store.IsConfigDeployed(ctx, kind, id)
	if err != nil {
		return mapDomainErr(err)
	}
	if !deployed {
		return nil
	}
	return g.requireOperate(ctx, fmt.Sprintf(
		"%s %q is deployed from config files; hand edits need %s or %s (or change the files and run 'flow config apply')",
		kind, ref, policy.CapPolicyOperate, policy.CapPolicySuperAdmin))
}

// written marks an object created or updated by config apply. A failure to
// mark is logged and reported: the write itself has committed.
func (g configGuard) written(ctx context.Context, apply bool, kind domain.ConfigKind, id string) error {
	if !apply || g.store == nil {
		return nil
	}
	if err := g.store.MarkConfigDeployed(ctx, kind, id, resolveActorFromContext(ctx, "")); err != nil {
		log.Error("config apply: mark deployed", "kind", kind, "id", id, "err", err)
		return huma.NewError(http.StatusInternalServerError, "the object was written but could not be marked as deployed from config files; run apply again")
	}
	return nil
}

// deleted removes a deleted object's mark.
func (g configGuard) deleted(ctx context.Context, kind domain.ConfigKind, id string) {
	if g.store == nil {
		return
	}
	if err := g.store.UnmarkConfigDeployed(ctx, kind, id); err != nil {
		log.Warn("unmark config deployed", "kind", kind, "id", id, "err", err)
	}
}

// MarkConfigDeployedInput is the input of mark-config-deployed.
type MarkConfigDeployedInput struct {
	Body struct {
		Kind string `json:"kind" enum:"project,vocabulary,template,instance" doc:"Object kind"`
		ID   string `json:"id" minLength:"1" doc:"Object ID or key"`
	}
}

// MarkConfigDeployedOutput is the output of mark-config-deployed.
type MarkConfigDeployedOutput struct {
	Body struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
}

// registerConfigDeployRoutes registers the endpoint "flow config apply"
// uses to mark declared objects that already match their files (so it does
// not write them) as deployed from config files.
func registerConfigDeployRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	guard := newConfigGuard(store, authz)
	huma.Register(api, huma.Operation{
		OperationID: "mark-config-deployed",
		Method:      http.MethodPost,
		Path:        "/v1/config/deployed",
		Summary:     "Mark an object as deployed from config files (policy:operate)",
		Description: "Used by 'flow config apply' for declared objects that already match their files. Hand edits of marked objects need policy:operate.",
		Tags:        []string{"Config"},
	}, func(ctx context.Context, input *MarkConfigDeployedInput) (*MarkConfigDeployedOutput, error) {
		kind := domain.ConfigKind(input.Body.Kind)
		if err := guard.create(ctx, true, kind); err != nil {
			return nil, err
		}
		var id string
		var err error
		switch kind {
		case domain.ConfigKindProject:
			var p *domain.Project
			if p, err = store.GetProject(ctx, projectIDOf(ctx, store, input.Body.ID)); err == nil {
				id = p.ID
			}
		case domain.ConfigKindVocabulary:
			var v *domain.Vocabulary
			if v, err = store.GetVocabulary(ctx, vocabularyIDOf(ctx, store, input.Body.ID)); err == nil {
				id = v.ID
			}
		case domain.ConfigKindTemplate:
			var t *domain.WorkflowTemplate
			if t, err = store.GetTemplate(ctx, templateIDOf(ctx, store, input.Body.ID)); err == nil {
				id = t.ID
			}
		case domain.ConfigKindInstance:
			var in *domain.WorkflowInstance
			if in, err = store.GetInstance(ctx, instanceIDOf(ctx, store, input.Body.ID)); err == nil {
				id = in.ID
			}
		default:
			return nil, huma.NewError(http.StatusBadRequest, fmt.Sprintf("unknown kind %q", input.Body.Kind))
		}
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := guard.written(ctx, true, kind, id); err != nil {
			return nil, err
		}
		out := &MarkConfigDeployedOutput{}
		out.Body.Kind, out.Body.ID = string(kind), id
		return out, nil
	})
}
