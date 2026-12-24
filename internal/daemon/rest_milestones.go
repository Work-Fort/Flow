// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// milestoneTeamsTimeout bounds the question to Hive's team directory for one
// read of team milestones.
const milestoneTeamsTimeout = 5 * time.Second

// --- milestone types ---

type MilestoneOutput struct {
	Body *domain.Milestone
}

type MilestoneListOutput struct {
	Body []*domain.Milestone
}

type MilestoneCompletionOutput struct {
	Body *domain.MilestoneCompletion
}

type CreateMilestoneInput struct {
	Body struct {
		Key         string     `json:"key" doc:"Key, unique in the scope: lowercase letters, digits, '.', '_' or '-'" minLength:"1"`
		Name        string     `json:"name" doc:"Display name" minLength:"1"`
		Description string     `json:"description,omitempty" doc:"Description"`
		ScopeType   string     `json:"scope_type" doc:"What the milestone plans for" enum:"project,team,org"`
		ScopeID     string     `json:"scope_id,omitempty" doc:"Project ID or key, or team ID; org milestones always use \"default\""`
		Status      string     `json:"status,omitempty" doc:"planned (default) or active; either way the milestone goes last" enum:"planned,active"`
		TargetDate  *time.Time `json:"target_date,omitempty" doc:"Target date"`
	}
}

type ListMilestonesInput struct {
	ScopeType string `query:"scope_type" doc:"Filter by scope type" enum:"project,team,org,"`
	ScopeID   string `query:"scope_id" doc:"Filter by scope ID (project ID or key, team ID, or \"default\")"`
	Status    string `query:"status" doc:"Filter by status" enum:"active,planned,completed,"`
}

type PatchMilestoneInput struct {
	ID   string `path:"id" doc:"Milestone ID"`
	Body struct {
		Key             *string    `json:"key,omitempty" doc:"New key"`
		Name            *string    `json:"name,omitempty" doc:"New name"`
		Description     *string    `json:"description,omitempty" doc:"New description"`
		TargetDate      *time.Time `json:"target_date,omitempty" doc:"New target date"`
		ClearTargetDate bool       `json:"clear_target_date,omitempty" doc:"Remove the target date"`
	}
}

type ActivateMilestoneInput struct {
	ID   string `path:"id" doc:"Milestone ID"`
	Body *struct {
		Position *int `json:"position,omitempty" doc:"1-based rank among the active milestones of the scope (clamped); omit to append it as the lowest-ranked one"`
	}
}

type CompleteMilestoneInput struct {
	ID   string `path:"id" doc:"Milestone ID"`
	Body *struct {
		CarryOverMilestoneID string `json:"carry_over_milestone_id,omitempty" doc:"Milestone that receives the open items; default: next active milestone of the scope, else first planned, else unassigned"`
		PromoteNext          *bool  `json:"promote_next,omitempty" doc:"Promote the first planned milestone of the scope: default only when no active milestone remains; true always; false never"`
	}
}

type MilestoneLinksOutput struct {
	Body *domain.MilestoneLinks
}

type ListMilestoneItemsInput struct {
	ID            string `path:"id" doc:"Milestone ID"`
	IncludeLinked bool   `query:"include_linked" default:"true" doc:"Include the items of every milestone linked below this one, transitively (default true); false lists only the milestone's own items"`
}

type LinkMilestoneInput struct {
	ID   string `path:"id" doc:"Parent milestone ID"`
	Body struct {
		ChildMilestoneID string `json:"child_milestone_id" doc:"Milestone to link below the parent; any scope" minLength:"1"`
	}
}

type UnlinkMilestoneInput struct {
	ID      string `path:"id" doc:"Parent milestone ID"`
	ChildID string `path:"child_id" doc:"Linked child milestone ID"`
}

type ReorderMilestonesInput struct {
	Body struct {
		ScopeType    string   `json:"scope_type" doc:"Scope type" enum:"project,team,org"`
		ScopeID      string   `json:"scope_id,omitempty" doc:"Scope ID (project ID or key, team ID); org: \"default\""`
		Status       string   `json:"status,omitempty" doc:"Which milestones to reorder; default: the status of the first one" enum:"active,planned,"`
		MilestoneIDs []string `json:"milestone_ids" doc:"Every milestone of that status in the scope, in the new order" minItems:"1"`
	}
}

// milestoneTarget is the project a milestone's scope is authorized on:
// project milestones on their project, team and org milestones on "*". Reading
// team and org milestones needs less: see milestoneReader.
func milestoneTarget(ctx context.Context, authz *AuthzService, scopeType domain.MilestoneScopeType, scopeID string) policy.ProjectRef {
	if scopeType == domain.MilestoneScopeProject {
		return authz.ResolveProject(ctx, scopeID)
	}
	return policy.ProjectRef{}
}

// milestoneScopeID resolves a project key to its ID and defaults org scopes.
func milestoneScopeID(ctx context.Context, store domain.Store, scopeType domain.MilestoneScopeType, scopeID string) (string, error) {
	if scopeType == domain.MilestoneScopeProject && scopeID != "" {
		scopeID = projectIDOf(ctx, store, scopeID)
	}
	return domain.NormalizeMilestoneScope(scopeType, scopeID)
}

// loadMilestoneAuthorized loads a milestone after checking capability on it.
// A missing milestone is reported only to callers that could see it, which
// for unknown IDs means "*" readers.
func loadMilestoneAuthorized(ctx context.Context, store domain.Store, authz *AuthzService, id, capability string) (*domain.Milestone, error) {
	m, err := store.GetMilestone(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		if err := requireAuthz(ctx, authz, capability, policy.ProjectRef{}); err != nil {
			return nil, err
		}
		return nil, mapDomainErr(err)
	}
	if err != nil {
		return nil, mapDomainErr(err)
	}
	if capability == policy.CapWorkItemRead {
		err = newMilestoneReader(store, authz).check(ctx, m)
	} else {
		err = authz.Authorize(ctx, capability, milestoneTarget(ctx, authz, m.ScopeType, m.ScopeID))
	}
	if err != nil {
		return nil, projectListErr(err)
	}
	return m, nil
}

// milestoneReader decides for one request which milestones the caller may
// read: those of a scope they may read (see scope), and, with a rule for some
// instances, those that have an item in one of these.
type milestoneReader struct {
	store domain.Store
	authz *AuthzService
	// scopes are the answers of scope so far.
	scopes map[milestoneScope]error
	// teams is Hive's team directory by team ID; nil until needed.
	teams map[string]domain.DirectoryTeam
	// byItem are the milestones of the items read through rules for some
	// instances; nil until needed.
	byItem map[string]bool
}

type milestoneScope struct {
	scopeType domain.MilestoneScopeType
	id        string
}

func newMilestoneReader(store domain.Store, authz *AuthzService) *milestoneReader {
	return &milestoneReader{store: store, authz: authz, scopes: map[milestoneScope]error{}}
}

// scope returns nil if the caller may read every milestone of a scope: with
// work_item:read on the project of a project scope, or on "*". For a team, being
// its member or work_item:read on one of its projects is enough; for the org,
// work_item:read on any project. Rules for some instances don't count here.
func (r *milestoneReader) scope(ctx context.Context, scopeType domain.MilestoneScopeType, id string) error {
	key := milestoneScope{scopeType, id}
	err, seen := r.scopes[key]
	if !seen {
		err = r.authz.Authorize(ctx, policy.CapWorkItemRead, milestoneTarget(ctx, r.authz, scopeType, id))
		if errors.Is(err, domain.ErrPermissionDenied) {
			switch scopeType {
			case domain.MilestoneScopeTeam:
				if r.readsTeam(ctx, id) {
					err = nil
				}
			case domain.MilestoneScopeOrg:
				err = r.authz.AuthorizeAnyProject(ctx, policy.CapWorkItemRead)
			}
		}
		r.scopes[key] = err
	}
	return err
}

// readsTeam reports whether the caller is a member of the Hive team with the
// ID, or may read the work items of one of its projects (see
// directoryProject). The team_id of an instance does not count, because whoever
// creates the instance chooses it freely.
func (r *milestoneReader) readsTeam(ctx context.Context, teamID string) bool {
	id, ok := flowauth.IdentityFromContext(ctx)
	if !ok || teamID == "" {
		return false
	}
	r.loadTeams(ctx)
	team, ok := r.teams[teamID]
	if !ok {
		return false
	}
	return isTeamMember(team, id) || slices.ContainsFunc(team.Projects, func(p domain.DirectoryProject) bool {
		ref, ok := r.directoryProject(ctx, p)
		return ok && r.authz.Authorize(ctx, policy.CapWorkItemRead, ref) == nil
	})
}

// directoryProject returns the Flow project of a project in Hive's directory:
// the one with its ID, else the one that has its name as key or name. Hive and
// Flow give their projects IDs of their own, so mostly the name decides. A name
// that Flow does not know still matches rules by name. It returns false if the
// project has no name either, or the lookup fails.
func (r *milestoneReader) directoryProject(ctx context.Context, p domain.DirectoryProject) (policy.ProjectRef, bool) {
	if p.ID != "" {
		found, err := r.store.GetProject(ctx, p.ID)
		if err == nil {
			return policy.RefOf(found), true
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return policy.ProjectRef{}, false
		}
	}
	if p.Name == "" {
		return policy.ProjectRef{}, false
	}
	ref, err := r.authz.ProjectFromRequest(ctx, p.Name)
	return ref, err == nil
}

// isTeamMember reports whether id is a member of team, by its principal or its
// exact username. A caller of an additional issuer never is.
func isTeamMember(team domain.DirectoryTeam, id flowauth.Identity) bool {
	return !id.External && slices.ContainsFunc(team.Members, func(m domain.DirectoryMember) bool {
		return m.Principal != "" && m.Principal == id.Subject || m.Username != "" && m.Username == id.Username
	})
}

// loadTeams asks Hive for its teams, once per request. Without an answer no
// team counts, so that only "*" readers see team milestones.
func (r *milestoneReader) loadTeams(ctx context.Context) {
	if r.teams != nil {
		return
	}
	r.teams = map[string]domain.DirectoryTeam{}
	if r.authz.teams == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, milestoneTeamsTimeout)
	defer cancel()
	list, err := r.authz.teams.ListTeams(ctx)
	if err != nil {
		log.Warn("team milestones checked without hive's team directory", "err", err)
		return
	}
	for _, t := range list {
		r.teams[t.ID] = t
	}
}

// check returns nil if the caller may read m.
func (r *milestoneReader) check(ctx context.Context, m *domain.Milestone) error {
	denied := r.scope(ctx, m.ScopeType, m.ScopeID)
	if !errors.Is(denied, domain.ErrPermissionDenied) {
		return denied
	}
	if err := r.loadByItem(ctx); err != nil {
		return err
	}
	if r.byItem[m.ID] {
		return nil
	}
	return denied
}

func (r *milestoneReader) loadByItem(ctx context.Context) error {
	if r.byItem != nil {
		return nil
	}
	instances, err := r.authz.byInstance(ctx, policy.CapWorkItemRead)
	if err != nil {
		return err
	}
	byItem := map[string]bool{}
	for _, inst := range instances {
		items, err := r.store.ListWorkItems(ctx, inst.ID, "", "", "")
		if err != nil {
			return err
		}
		for _, w := range items {
			if w.MilestoneID != "" {
				byItem[w.MilestoneID] = true
			}
		}
	}
	r.byItem = byItem
	return nil
}

// readable returns the milestones of list that the caller may read.
func (r *milestoneReader) readable(ctx context.Context, list []*domain.Milestone) ([]*domain.Milestone, error) {
	out := make([]*domain.Milestone, 0, len(list))
	for _, m := range list {
		switch err := r.check(ctx, m); {
		case err == nil:
			out = append(out, m)
		case !errors.Is(err, domain.ErrPermissionDenied):
			return nil, err
		}
	}
	return out, nil
}

// checkNewItemMilestone refuses a new item in a milestone that the caller may
// not read, if they may only create items in the instance: the item would let
// them read it. Who may change items there plans freely, as before.
func checkNewItemMilestone(ctx context.Context, store domain.Store, authz *AuthzService, instanceID, milestoneID string) error {
	if milestoneID == "" || authz.Authorize(ctx, policy.CapWorkItemTransition, authz.ResolveInstanceProject(ctx, instanceID)) == nil {
		return nil
	}
	_, err := loadMilestoneAuthorized(ctx, store, authz, milestoneID, policy.CapWorkItemRead)
	return err
}

func registerMilestoneRoutes(api huma.API, store domain.Store, svc *workflow.Service, authz *AuthzService) {
	huma.Register(api, huma.Operation{
		OperationID:   "create-milestone",
		Method:        http.MethodPost,
		Path:          "/v1/milestones",
		Summary:       "Create a milestone (appended last among the scope's planned or active milestones)",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Milestones"},
	}, func(ctx context.Context, input *CreateMilestoneInput) (*MilestoneOutput, error) {
		scopeType := domain.MilestoneScopeType(input.Body.ScopeType)
		scopeID, err := milestoneScopeID(ctx, store, scopeType, input.Body.ScopeID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := requireAuthz(ctx, authz, "work_item:write", milestoneTarget(ctx, authz, scopeType, scopeID)); err != nil {
			return nil, err
		}
		if scopeType == domain.MilestoneScopeProject {
			if _, err := store.GetProject(ctx, scopeID); err != nil {
				if errors.Is(err, domain.ErrNotFound) {
					return nil, huma.Error400BadRequest("project " + input.Body.ScopeID + " does not exist")
				}
				return nil, mapDomainErr(err)
			}
		}
		m := &domain.Milestone{
			Key: input.Body.Key, Name: input.Body.Name, Description: input.Body.Description,
			ScopeType: scopeType, ScopeID: scopeID, Status: domain.MilestoneStatus(input.Body.Status),
			TargetDate: input.Body.TargetDate,
		}
		if err := svc.CreateMilestone(ctx, m, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneOutput{Body: m}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-milestones",
		Method:      http.MethodGet,
		Path:        "/v1/milestones",
		Summary:     "List milestones: active, then planned, then completed, each by position",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *ListMilestonesInput) (*MilestoneListOutput, error) {
		f := domain.MilestoneFilter{ScopeType: domain.MilestoneScopeType(input.ScopeType), Status: domain.MilestoneStatus(input.Status)}
		if input.ScopeID != "" {
			f.ScopeID = input.ScopeID
			if f.ScopeType == domain.MilestoneScopeProject {
				f.ScopeID = projectIDOf(ctx, store, input.ScopeID)
			}
		}
		if f.ScopeType == domain.MilestoneScopeOrg && f.ScopeID == "" {
			f.ScopeID = domain.DefaultOrgScopeID
		}
		reader := newMilestoneReader(store, authz)
		var denied error
		if f.ScopeType != "" && f.ScopeID != "" {
			denied = reader.scope(ctx, f.ScopeType, f.ScopeID)
		}
		list, err := store.ListMilestones(ctx, f)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out, err := reader.readable(ctx, list)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		// Rules for some instances can show milestones of a scope that the
		// caller may not read as a whole.
		if denied != nil && len(out) == 0 {
			return nil, projectListErr(denied)
		}
		return &MilestoneListOutput{Body: out}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-milestone",
		Method:      http.MethodGet,
		Path:        "/v1/milestones/{id}",
		Summary:     "Get a milestone",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *IDPathInput) (*MilestoneOutput, error) {
		m, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:read")
		if err != nil {
			return nil, err
		}
		return &MilestoneOutput{Body: m}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-milestone",
		Method:      http.MethodPatch,
		Path:        "/v1/milestones/{id}",
		Summary:     "Update a milestone's key, name, description or target date",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *PatchMilestoneInput) (*MilestoneOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		m, err := store.UpdateMilestone(ctx, input.ID, &domain.MilestonePatch{
			Key: input.Body.Key, Name: input.Body.Name, Description: input.Body.Description,
			TargetDate: input.Body.TargetDate, ClearTargetDate: input.Body.ClearTargetDate,
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneOutput{Body: m}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID:   "delete-milestone",
		Method:        http.MethodDelete,
		Path:          "/v1/milestones/{id}",
		Summary:       "Delete a milestone; its items become unassigned",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Milestones"},
	}, func(ctx context.Context, input *IDPathInput) (*struct{}, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		if err := svc.DeleteMilestone(ctx, input.ID, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "activate-milestone",
		Method:      http.MethodPost,
		Path:        "/v1/milestones/{id}/activate",
		Summary:     "Make a milestone active at a position without demoting other active milestones",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *ActivateMilestoneInput) (*MilestoneOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		position := 0
		if input.Body != nil && input.Body.Position != nil {
			position = max(*input.Body.Position, 1)
		}
		m, err := svc.ActivateMilestone(ctx, input.ID, position, resolveActorFromContext(ctx, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneOutput{Body: m}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "complete-milestone",
		Method:      http.MethodPost,
		Path:        "/v1/milestones/{id}/complete",
		Summary:     "Complete a milestone, carrying its open items over and optionally promoting the next planned one",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *CompleteMilestoneInput) (*MilestoneCompletionOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		var req domain.CompleteMilestoneRequest
		if input.Body != nil {
			req.CarryOverMilestoneID, req.PromoteNext = input.Body.CarryOverMilestoneID, input.Body.PromoteNext
		}
		if req.CarryOverMilestoneID != "" {
			if dest, err := store.GetMilestone(ctx, req.CarryOverMilestoneID); err == nil {
				if err := requireAuthz(ctx, authz, "work_item:write", milestoneTarget(ctx, authz, dest.ScopeType, dest.ScopeID)); err != nil {
					return nil, err
				}
			}
		}
		res, err := svc.CompleteMilestone(ctx, input.ID, req, resolveActorFromContext(ctx, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneCompletionOutput{Body: res}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "reorder-milestones",
		Method:      http.MethodPost,
		Path:        "/v1/milestones/reorder",
		Summary:     "Set the order of the active (or planned) milestones of a scope",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *ReorderMilestonesInput) (*MilestoneListOutput, error) {
		scopeType := domain.MilestoneScopeType(input.Body.ScopeType)
		scopeID, err := milestoneScopeID(ctx, store, scopeType, input.Body.ScopeID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if err := requireAuthz(ctx, authz, "work_item:write", milestoneTarget(ctx, authz, scopeType, scopeID)); err != nil {
			return nil, err
		}
		list, err := svc.ReorderMilestones(ctx, scopeType, scopeID, domain.MilestoneStatus(input.Body.Status), input.Body.MilestoneIDs, resolveActorFromContext(ctx, ""))
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneListOutput{Body: list}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-milestone-items",
		Method:      http.MethodGet,
		Path:        "/v1/milestones/{id}/items",
		Summary:     "List the work items of a milestone and (by default) of every milestone linked below it, across instances, by rank",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *ListMilestoneItemsInput) (*WorkItemListOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:read"); err != nil {
			return nil, err
		}
		items, err := store.ListMilestoneItems(ctx, input.ID, input.IncludeLinked)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		resp := make([]workItemResponse, 0, len(items))
		for _, w := range items {
			// Org and team milestones and linked milestones span projects:
			// skip items the caller cannot read.
			if requireAuthz(ctx, authz, "work_item:read", authz.ResolveInstanceProject(ctx, w.InstanceID)) != nil {
				continue
			}
			resp = append(resp, workItemToResponse(w))
		}
		return &WorkItemListOutput{Body: resp}, nil
	})

	// readableLinks lists the milestones linked to id that the caller may
	// read.
	readableLinks := func(ctx context.Context, id string) (*MilestoneLinksOutput, error) {
		children, parents, err := store.ListLinkedMilestones(ctx, id)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		r := newMilestoneReader(store, authz)
		if children, err = r.readable(ctx, children); err != nil {
			return nil, mapDomainErr(err)
		}
		if parents, err = r.readable(ctx, parents); err != nil {
			return nil, mapDomainErr(err)
		}
		return &MilestoneLinksOutput{Body: &domain.MilestoneLinks{Children: children, Parents: parents}}, nil
	}

	huma.Register(api, huma.Operation{
		OperationID: "list-milestone-links",
		Method:      http.MethodGet,
		Path:        "/v1/milestones/{id}/links",
		Summary:     "List the milestones directly linked below (children) and above (parents) a milestone",
		Tags:        []string{"Milestones"},
	}, func(ctx context.Context, input *IDPathInput) (*MilestoneLinksOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:read"); err != nil {
			return nil, err
		}
		return readableLinks(ctx, input.ID)
	})

	huma.Register(api, huma.Operation{
		OperationID:   "link-milestone",
		Method:        http.MethodPost,
		Path:          "/v1/milestones/{id}/links",
		Summary:       "Link a child milestone of any scope below a milestone; its items roll up into the parent",
		DefaultStatus: http.StatusCreated,
		Tags:          []string{"Milestones"},
	}, func(ctx context.Context, input *LinkMilestoneInput) (*MilestoneLinksOutput, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.Body.ChildMilestoneID, "work_item:read"); err != nil {
			return nil, err
		}
		if err := svc.LinkMilestone(ctx, input.ID, input.Body.ChildMilestoneID, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return readableLinks(ctx, input.ID)
	})

	huma.Register(api, huma.Operation{
		OperationID:   "unlink-milestone",
		Method:        http.MethodDelete,
		Path:          "/v1/milestones/{id}/links/{child_id}",
		Summary:       "Remove the link of a child milestone below a milestone",
		DefaultStatus: http.StatusNoContent,
		Tags:          []string{"Milestones"},
	}, func(ctx context.Context, input *UnlinkMilestoneInput) (*struct{}, error) {
		if _, err := loadMilestoneAuthorized(ctx, store, authz, input.ID, "work_item:write"); err != nil {
			return nil, err
		}
		if err := svc.UnlinkMilestone(ctx, input.ID, input.ChildID, resolveActorFromContext(ctx, "")); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})
}
