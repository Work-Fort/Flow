// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// Reference kinds returned by POST /v1/refs.
const (
	refKindWorkItem   = "work_item"
	refKindStep       = "step"
	refKindTransition = "transition"
	refKindInstance   = "instance"
)

// ResolveRefsInput is the request body of POST /v1/refs.
type ResolveRefsInput struct {
	Body struct {
		IDs []string `json:"ids" maxItems:"100" doc:"Work item (wi_), step (stp_), transition (trn_), or instance (ins_) IDs"`
	}
}

type refEntry struct {
	ID       string `json:"id"`
	Kind     string `json:"kind" enum:"work_item,step,transition,instance"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Status   string `json:"status,omitempty"`
	Tone     string `json:"tone,omitempty" enum:"neutral,info,success,warning,danger"`
	URL      string `json:"url,omitempty"`
	Diagram  string `json:"diagram,omitempty"`
}

// ResolveRefsOutput maps each resolved ID to its entry.
type ResolveRefsOutput struct {
	Body struct {
		Refs map[string]refEntry `json:"refs"`
	}
}

func registerRefRoutes(api huma.API, store domain.Store, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID: "resolve-refs",
		Method:      http.MethodPost,
		Path:        "/v1/refs",
		Summary:     "Resolve work item, step, transition, and instance IDs",
		Description: "IDs that do not exist or that the caller may not read are omitted from the result.",
		Tags:        []string{"Refs"},
	}, func(ctx context.Context, input *ResolveRefsInput) (*ResolveRefsOutput, error) {
		r := newRefResolver(store, authz)
		out := &ResolveRefsOutput{}
		out.Body.Refs = map[string]refEntry{}
		seen := make(map[string]bool, len(input.Body.IDs))
		for _, raw := range input.Body.IDs {
			id := strings.TrimSpace(raw)
			// No stored ID contains NUL, and Postgres rejects it in a query.
			if seen[id] || strings.ContainsRune(id, 0) {
				continue
			}
			seen[id] = true

			entry, err := r.resolve(ctx, id)
			if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrPermissionDenied) {
				continue
			}
			if err != nil {
				return nil, mapDomainErr(err)
			}
			if entry != nil {
				out.Body.Refs[id] = *entry
			}
		}
		return out, nil
	})
}

// refGrant is one authorization question, whose answer a request reuses.
type refGrant struct {
	capability string
	project    policy.ProjectRef
}

// refResolver memoizes lookups for the duration of one request.
type refResolver struct {
	store     domain.Store
	authz     *AuthzService
	allowed   map[refGrant]error
	instances map[string]*domain.WorkflowInstance
	templates map[string]*refTemplate
	projects  map[string]policy.ProjectRef
	repos     map[string]instanceRepos // see prLink
}

func newRefResolver(store domain.Store, authz *AuthzService) *refResolver {
	return &refResolver{
		store:     store,
		authz:     authz,
		allowed:   map[refGrant]error{},
		instances: map[string]*domain.WorkflowInstance{},
		templates: map[string]*refTemplate{},
		projects:  map[string]policy.ProjectRef{},
	}
}

// resolve returns nil, nil for an ID with an unrecognized prefix.
func (r *refResolver) resolve(ctx context.Context, id string) (*refEntry, error) {
	switch {
	case strings.HasPrefix(id, "wi_"):
		return r.workItem(ctx, id)
	case strings.HasPrefix(id, "stp_"):
		return r.step(ctx, id)
	case strings.HasPrefix(id, "trn_"):
		return r.transition(ctx, id)
	case strings.HasPrefix(id, "ins_"):
		return r.workflowInstance(ctx, id)
	}
	return nil, nil
}

func (r *refResolver) workItem(ctx context.Context, id string) (*refEntry, error) {
	wi, err := r.store.GetWorkItem(ctx, id)
	if err != nil {
		return nil, err
	}
	inst, err := r.instance(ctx, wi.InstanceID)
	if err != nil {
		return nil, err
	}
	project, err := r.project(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := r.authorize(ctx, "work_item:read", project.In(inst)); err != nil {
		return nil, err
	}

	entry := &refEntry{
		ID:       wi.ID,
		Kind:     refKindWorkItem,
		Title:    wi.Title,
		Subtitle: inst.Name,
		URL:      workItemURL(wi.ID, inst.ProjectID),
	}

	tpl, err := r.template(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		return entry, nil
	}
	if err != nil {
		return nil, err
	}
	if step, ok := tpl.steps[wi.CurrentStepID]; ok {
		entry.Status = step.Name
		entry.Tone = tpl.stepTone(step)
		entry.Diagram = tpl.diagram(step.ID, "")
	}
	return entry, nil
}

// workItemURL is the canonical Flow UI link of a work item.
func workItemURL(id, projectID string) string {
	link := "/flow/work-items/" + url.PathEscape(id)
	if projectID != "" {
		link += "?project_id=" + url.QueryEscape(projectID)
	}
	return link
}

func (r *refResolver) step(ctx context.Context, id string) (*refEntry, error) {
	if err := r.authorize(ctx, "template:read", policy.ProjectRef{}); err != nil {
		return nil, err
	}
	step, err := r.store.GetStep(ctx, id)
	if err != nil {
		return nil, err
	}
	tpl, err := r.template(ctx, step.TemplateID)
	if err != nil {
		return nil, err
	}
	return &refEntry{
		ID:       step.ID,
		Kind:     refKindStep,
		Title:    step.Name,
		Subtitle: tpl.name,
		Status:   string(step.Type),
		Tone:     tpl.stepTone(*step),
		Diagram:  tpl.diagram(step.ID, ""),
	}, nil
}

func (r *refResolver) transition(ctx context.Context, id string) (*refEntry, error) {
	if err := r.authorize(ctx, "template:read", policy.ProjectRef{}); err != nil {
		return nil, err
	}
	tr, err := r.store.GetTransition(ctx, id)
	if err != nil {
		return nil, err
	}
	tpl, err := r.template(ctx, tr.TemplateID)
	if err != nil {
		return nil, err
	}
	entry := &refEntry{
		ID:       tr.ID,
		Kind:     refKindTransition,
		Title:    tr.Name,
		Subtitle: tpl.name,
		Diagram:  tpl.diagram("", tr.ID),
	}
	from, fromOK := tpl.steps[tr.FromStepID]
	to, toOK := tpl.steps[tr.ToStepID]
	if fromOK && toOK {
		entry.Status = from.Name + " -> " + to.Name
		if to.Position < from.Position {
			entry.Tone = toneWarning
		} else {
			entry.Tone = tpl.stepTone(to)
		}
	}
	return entry, nil
}

func (r *refResolver) workflowInstance(ctx context.Context, id string) (*refEntry, error) {
	inst, err := r.instance(ctx, id)
	if err != nil {
		return nil, err
	}
	project, err := r.project(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := r.authorize(ctx, "instance:read", project.In(inst)); err != nil {
		return nil, err
	}

	entry := &refEntry{
		ID:     inst.ID,
		Kind:   refKindInstance,
		Title:  inst.Name,
		Status: string(inst.Status),
		Tone:   instanceTone(inst.Status),
		URL:    instanceBoardURL(inst.ID, inst.ProjectID),
	}
	tpl, err := r.template(ctx, inst.TemplateID)
	if errors.Is(err, domain.ErrNotFound) {
		return entry, nil
	}
	if err != nil {
		return nil, err
	}
	entry.Subtitle = tpl.name
	return entry, nil
}

func instanceTone(status domain.InstanceStatus) string {
	switch status {
	case domain.InstanceStatusActive:
		return toneInfo
	case domain.InstanceStatusPaused:
		return toneWarning
	case domain.InstanceStatusCompleted:
		return toneSuccess
	default:
		return toneNeutral
	}
}

// instanceBoardURL is the Flow UI link of an instance's board.
func instanceBoardURL(id, projectID string) string {
	link := "/flow/work-items?view=board&instance_id=" + url.QueryEscape(id)
	if projectID != "" {
		link += "&project_id=" + url.QueryEscape(projectID)
	}
	return link
}

func (r *refResolver) authorize(ctx context.Context, capability string, project policy.ProjectRef) error {
	if r.authz == nil {
		return nil
	}
	if project.Instance != (policy.InstanceRef{}) {
		// A grant on the whole project covers its instances, and only rules for
		// some instances tell these apart.
		whole := project
		whole.Instance = policy.InstanceRef{}
		if err := r.authorize(ctx, capability, whole); !errors.Is(err, domain.ErrPermissionDenied) || r.authz.instanceRules() == nil {
			return err
		}
	}
	key := refGrant{capability, project}
	err, ok := r.allowed[key]
	if !ok {
		err = r.authz.Authorize(ctx, capability, project)
		r.allowed[key] = err
	}
	return err
}

func (r *refResolver) instance(ctx context.Context, id string) (*domain.WorkflowInstance, error) {
	if inst, ok := r.instances[id]; ok {
		return inst, nil
	}
	inst, err := r.store.GetInstance(ctx, id)
	if err != nil {
		return nil, err
	}
	r.instances[id] = inst
	return inst, nil
}

// project returns an empty reference for an unbound instance or a missing project, which
// matches how the other work item routes evaluate policy.
func (r *refResolver) project(ctx context.Context, id string) (policy.ProjectRef, error) {
	if id == "" {
		return policy.ProjectRef{}, nil
	}
	if ref, ok := r.projects[id]; ok {
		return ref, nil
	}
	var ref policy.ProjectRef
	p, err := r.store.GetProject(ctx, id)
	switch {
	case err == nil:
		ref = policy.RefOf(p)
	case !errors.Is(err, domain.ErrNotFound):
		return policy.ProjectRef{}, err
	}
	r.projects[id] = ref
	return ref, nil
}

func (r *refResolver) template(ctx context.Context, id string) (*refTemplate, error) {
	if tpl, ok := r.templates[id]; ok {
		return tpl, nil
	}
	t, err := r.store.GetTemplate(ctx, id)
	if err != nil {
		return nil, err
	}
	tpl := newRefTemplate(t)
	r.templates[id] = tpl
	return tpl, nil
}
