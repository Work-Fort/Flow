// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
)

// registerMilestoneTools adds the milestone planning tools. Authorization
// matches REST: writes need project milestones' project, or "*" for team and org
// milestones; milestoneReader decides reads.
func registerMilestoneTools(s *server.MCPServer, deps MCPDeps) {
	authorizeMilestone := func(ctx context.Context, capability, id string) (*domain.Milestone, error) {
		m, err := deps.Store.GetMilestone(ctx, id)
		if err != nil {
			return nil, err
		}
		if capability == policy.CapWorkItemRead {
			return m, newMilestoneReader(deps.Store, deps.Authz).check(ctx, m)
		}
		if err := deps.Authz.Authorize(ctx, capability, milestoneTarget(ctx, deps.Authz, m.ScopeType, m.ScopeID)); err != nil {
			return nil, err
		}
		return m, nil
	}
	actor := func(ctx context.Context) string { return resolveActorFromContext(ctx, "") }

	s.AddTool(
		mcp.NewTool("list_milestones",
			mcp.WithDescription("List milestones: active ones by rank (#1 is the current focus; together they sit above the active cutline), then planned ones by rank, then completed ones."),
			mcp.WithString("scope_type", mcp.Description("Filter by scope type: project, team or org")),
			mcp.WithString("scope_id", mcp.Description("Filter by scope: project ID or key, or team ID")),
			mcp.WithString("status", mcp.Description("Filter by status: active, planned or completed")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			f := domain.MilestoneFilter{
				ScopeType: domain.MilestoneScopeType(req.GetString("scope_type", "")),
				ScopeID:   req.GetString("scope_id", ""),
				Status:    domain.MilestoneStatus(req.GetString("status", "")),
			}
			if f.ScopeType == domain.MilestoneScopeProject && f.ScopeID != "" {
				f.ScopeID = projectIDOf(ctx, deps.Store, f.ScopeID)
			}
			if f.ScopeType == domain.MilestoneScopeOrg && f.ScopeID == "" {
				f.ScopeID = domain.DefaultOrgScopeID
			}
			list, err := deps.Store.ListMilestones(ctx, f)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list milestones failed: %v", err)), nil
			}
			out, err := newMilestoneReader(deps.Store, deps.Authz).readable(ctx, list)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list milestones failed: %v", err)), nil
			}
			return jsonResult(out)
		},
	)

	s.AddTool(
		mcp.NewTool("create_milestone",
			mcp.WithDescription("Create a milestone, appended last among the scope's planned (or active) milestones."),
			mcp.WithString("key", mcp.Required(), mcp.Description("Key, unique in the scope: lowercase letters, digits, '.', '_' or '-'")),
			mcp.WithString("name", mcp.Required(), mcp.Description("Display name")),
			mcp.WithString("scope_type", mcp.Required(), mcp.Description("project, team or org")),
			mcp.WithString("scope_id", mcp.Description("Project ID or key, or team ID; org milestones need none")),
			mcp.WithString("description", mcp.Description("Description")),
			mcp.WithString("status", mcp.Description("planned (default) or active")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			scopeType := domain.MilestoneScopeType(req.GetString("scope_type", ""))
			scopeID, err := milestoneScopeID(ctx, deps.Store, scopeType, req.GetString("scope_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := deps.Authz.Authorize(ctx, "work_item:write", milestoneTarget(ctx, deps.Authz, scopeType, scopeID)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if scopeType == domain.MilestoneScopeProject {
				if _, err := deps.Store.GetProject(ctx, scopeID); err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("project %s: %v", scopeID, err)), nil
				}
			}
			m := &domain.Milestone{
				Key: req.GetString("key", ""), Name: req.GetString("name", ""), Description: req.GetString("description", ""),
				ScopeType: scopeType, ScopeID: scopeID, Status: domain.MilestoneStatus(req.GetString("status", "")),
			}
			if err := deps.Svc.CreateMilestone(ctx, m, actor(ctx)); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("create milestone failed: %v", err)), nil
			}
			return jsonResult(m)
		},
	)

	s.AddTool(
		mcp.NewTool("activate_milestone",
			mcp.WithDescription("Make a milestone active (above the cutline) without demoting other active milestones."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Milestone ID")),
			mcp.WithNumber("position", mcp.Description("1-based rank among active milestones (clamped); omit to append it last")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:write", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			position := 0
			if _, ok := req.GetArguments()["position"]; ok {
				position = max(req.GetInt("position", 1), 1)
			}
			m, err := deps.Svc.ActivateMilestone(ctx, id, position, actor(ctx))
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("activate milestone failed: %v", err)), nil
			}
			return jsonResult(m)
		},
	)

	s.AddTool(
		mcp.NewTool("complete_milestone",
			mcp.WithDescription("Complete a milestone. Its open items move to the top of carry_over_milestone_id (default: next active milestone of the scope, else first planned, else unassigned); icebox items are never touched."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Milestone ID")),
			mcp.WithString("carry_over_milestone_id", mcp.Description("Milestone that receives the open items")),
			mcp.WithBoolean("promote_next", mcp.Description("Promote the first planned milestone: default only when no active milestone remains; true always; false never")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:write", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			cr := domain.CompleteMilestoneRequest{CarryOverMilestoneID: req.GetString("carry_over_milestone_id", "")}
			if _, ok := req.GetArguments()["promote_next"]; ok {
				v := req.GetBool("promote_next", false)
				cr.PromoteNext = &v
			}
			if cr.CarryOverMilestoneID != "" {
				if _, err := authorizeMilestone(ctx, "work_item:write", cr.CarryOverMilestoneID); err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
			}
			res, err := deps.Svc.CompleteMilestone(ctx, id, cr, actor(ctx))
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("complete milestone failed: %v", err)), nil
			}
			return jsonResult(res)
		},
	)

	s.AddTool(
		mcp.NewTool("reorder_milestones",
			mcp.WithDescription("Set the rank order of all active (or planned) milestones of a scope."),
			mcp.WithString("scope_type", mcp.Required(), mcp.Description("project, team or org")),
			mcp.WithString("scope_id", mcp.Description("Project ID or key, or team ID; org scopes need none")),
			mcp.WithString("status", mcp.Description("active or planned (default: the status of the first milestone)")),
			mcp.WithArray("milestone_ids", mcp.Required(), mcp.WithStringItems(), mcp.Description("Every milestone of that status in the scope, in the new order")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			scopeType := domain.MilestoneScopeType(req.GetString("scope_type", ""))
			scopeID, err := milestoneScopeID(ctx, deps.Store, scopeType, req.GetString("scope_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := deps.Authz.Authorize(ctx, "work_item:write", milestoneTarget(ctx, deps.Authz, scopeType, scopeID)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			list, err := deps.Svc.ReorderMilestones(ctx, scopeType, scopeID, domain.MilestoneStatus(req.GetString("status", "")),
				req.GetStringSlice("milestone_ids", nil), actor(ctx))
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("reorder milestones failed: %v", err)), nil
			}
			return jsonResult(list)
		},
	)

	links := func(ctx context.Context, id string) (*mcp.CallToolResult, error) {
		children, parents, err := deps.Store.ListLinkedMilestones(ctx, id)
		if err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("list milestone links failed: %v", err)), nil
		}
		r := newMilestoneReader(deps.Store, deps.Authz)
		if children, err = r.readable(ctx, children); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("list milestone links failed: %v", err)), nil
		}
		if parents, err = r.readable(ctx, parents); err != nil {
			return mcp.NewToolResultError(fmt.Sprintf("list milestone links failed: %v", err)), nil
		}
		return jsonResult(&domain.MilestoneLinks{Children: children, Parents: parents})
	}

	s.AddTool(
		mcp.NewTool("list_milestone_items",
			mcp.WithDescription("List the work items of a milestone across instances, by rank. By default includes the items of every milestone linked below it (transitively), each item once; items in projects you cannot read are left out."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Milestone ID")),
			mcp.WithBoolean("include_linked", mcp.Description("Include items of linked child milestones (default true); false lists only the milestone's own items")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:read", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			items, err := deps.Store.ListMilestoneItems(ctx, id, req.GetBool("include_linked", true))
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list milestone items failed: %v", err)), nil
			}
			out := make([]workItemResponse, 0, len(items))
			for _, w := range items {
				if deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveInstanceProject(ctx, w.InstanceID)) != nil {
					continue
				}
				out = append(out, workItemToResponse(w))
			}
			return jsonResult(out)
		},
	)

	s.AddTool(
		mcp.NewTool("list_milestone_links",
			mcp.WithDescription("List the milestones directly linked below (children) and above (parents) a milestone; ones you cannot read are left out."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Milestone ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:read", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return links(ctx, id)
		},
	)

	s.AddTool(
		mcp.NewTool("link_milestone",
			mcp.WithDescription("Link a child milestone (any project, team or org scope) below a parent milestone, so the parent's item rollup includes the child's items. Needs write on the parent and read on the child; cycles are refused."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Parent milestone ID")),
			mcp.WithString("child_milestone_id", mcp.Required(), mcp.Description("Child milestone ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id, child := req.GetString("milestone_id", ""), req.GetString("child_milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:write", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if _, err := authorizeMilestone(ctx, "work_item:read", child); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := deps.Svc.LinkMilestone(ctx, id, child, actor(ctx)); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("link milestone failed: %v", err)), nil
			}
			return links(ctx, id)
		},
	)

	s.AddTool(
		mcp.NewTool("unlink_milestone",
			mcp.WithDescription("Remove the link of a child milestone below a parent milestone. Needs write on the parent."),
			mcp.WithString("milestone_id", mcp.Required(), mcp.Description("Parent milestone ID")),
			mcp.WithString("child_milestone_id", mcp.Required(), mcp.Description("Child milestone ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id, child := req.GetString("milestone_id", ""), req.GetString("child_milestone_id", "")
			if _, err := authorizeMilestone(ctx, "work_item:write", id); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := deps.Svc.UnlinkMilestone(ctx, id, child, actor(ctx)); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("unlink milestone failed: %v", err)), nil
			}
			return links(ctx, id)
		},
	)
}
