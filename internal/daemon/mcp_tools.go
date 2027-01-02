// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Work-Fort/Proto/wire"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// jsonResult serializes v to indented JSON and returns it as an MCP text result.
func jsonResult(v any) (*mcp.CallToolResult, error) {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal result: %w", err)
	}
	return mcp.NewToolResultText(string(data)), nil
}

// jsonResultWarn is jsonResult with each warning as text of its own.
func jsonResultWarn(v any, warnings []string) (*mcp.CallToolResult, error) {
	res, err := jsonResult(v)
	if err != nil {
		return nil, err
	}
	for _, w := range warnings {
		res.Content = append(res.Content, mcp.NewTextContent("Warning: "+w))
	}
	return res, nil
}

// jsonArg returns an argument as JSON, "null" if it is missing. Agents also
// send objects as JSON text.
func jsonArg(req mcp.CallToolRequest, name string) json.RawMessage {
	v := req.GetArguments()[name]
	if text, ok := v.(string); ok && json.Valid([]byte(text)) {
		return json.RawMessage(text)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return raw
}

// dependsOnArg reads an argument that lists work item IDs.
func dependsOnArg(req mcp.CallToolRequest, name string) ([]string, error) {
	ids, err := domain.ParseDependsOn(jsonArg(req, name))
	if err != nil {
		return nil, fmt.Errorf("%w: %s must be a list of work item IDs", domain.ErrValidation, name)
	}
	return ids, nil
}

// stringsArg returns the list of strings given as name; nil when it is not given.
func stringsArg(req mcp.CallToolRequest, name string) ([]string, error) {
	raw := jsonArg(req, name)
	if len(raw) == 0 || domain.IsJSONNull(raw) {
		return nil, nil
	}
	out := []string{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("%w: %s must be a list of strings", domain.ErrValidation, name)
	}
	return out, nil
}

// agentToRead returns the agent whose items or project a caller asks for, by
// default the authenticated caller, and whether that is the caller. What
// belongs to another agent must be checked against the project it is in.
func agentToRead(ctx context.Context, authz *AuthzService, named string) (agentID string, own bool, err error) {
	if err := authz.RequireIdentity(ctx); err != nil {
		return "", false, err
	}
	if named = strings.TrimSpace(named); named == "" {
		named = callerName(ctx)
	}
	if named == "" {
		return "", false, fmt.Errorf("%w: agent_id is required without authentication", domain.ErrValidation)
	}
	return named, isSelf(ctx, named), nil
}

// RegisterTools registers every MCP tool the adjutant needs;
// count is asserted in TestRegisterTools_Count.
func RegisterTools(s *server.MCPServer, deps MCPDeps) {
	// list_templates
	s.AddTool(
		mcp.NewTool("list_templates",
			mcp.WithDescription("List all workflow templates."),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.Authorize(ctx, "template:read", policy.ProjectRef{}); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			templates, err := deps.Store.ListTemplates(ctx)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list templates failed: %v", err)), nil
			}
			return jsonResult(templates)
		},
	)

	// get_template
	s.AddTool(
		mcp.NewTool("get_template",
			mcp.WithDescription("Get a workflow template by ID or key."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Template ID or key")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.Authorize(ctx, "template:read", policy.ProjectRef{}); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			id := templateIDOf(ctx, deps.Store, req.GetString("id", ""))
			tmpl, err := deps.Store.GetTemplate(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get template failed: %v", err)), nil
			}
			return jsonResult(tmpl)
		},
	)

	// create_instance
	s.AddTool(
		mcp.NewTool("create_instance",
			mcp.WithDescription("Create a workflow instance from a template."),
			mcp.WithString("template_id", mcp.Required(), mcp.Description("Template ID or key")),
			mcp.WithString("team_id", mcp.Required(), mcp.Description("Team ID")),
			mcp.WithString("lead", mcp.Description("Hive agent ID of the agent to wake when an item enters a gate or review step")),
			mcp.WithString("name", mcp.Required(), mcp.Description("Instance name")),
			mcp.WithString("key", mcp.Description("Stable instance key, unique among instances (derived from the name if omitted)")),
			mcp.WithNumber("max_wip", mcp.Min(0), mcp.Description("How many items may be active (past the first step and not at a final one) at once; 0 or omitted is no limit")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.Authorize(ctx, "instance:write", policy.ProjectRef{}); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			templateID := templateIDOf(ctx, deps.Store, req.GetString("template_id", ""))
			key := req.GetString("key", "")
			if err := validKeyOrEmpty(key); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			teamID := req.GetString("team_id", "")
			name := req.GetString("name", "")

			tmpl, err := deps.Store.GetTemplate(ctx, templateID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get template failed: %v", err)), nil
			}
			inst := &domain.WorkflowInstance{
				ID:              NewID("ins"),
				Key:             key,
				TemplateID:      templateID,
				TemplateVersion: tmpl.Version,
				TeamID:          teamID,
				Lead:            strings.TrimSpace(req.GetString("lead", "")),
				Name:            name,
				Status:          domain.InstanceStatusActive,
				MaxWIP:          req.GetInt("max_wip", 0),
			}
			if err := deps.Svc.CheckInstanceWorkerResources(ctx, inst, nil); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := deps.Store.CreateInstance(ctx, inst); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("create instance failed: %v", err)), nil
			}
			created, err := deps.Store.GetInstance(ctx, inst.ID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get instance failed: %v", err)), nil
			}
			return jsonResult(created)
		},
	)

	// update_instance
	s.AddTool(
		mcp.NewTool("update_instance",
			mcp.WithDescription("Move a workflow instance, with its items, to another team or project. Refused while open items are in milestones of the old team or project."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Instance ID or key")),
			mcp.WithString("team_id", mcp.Description("Team ID to move the instance to; omit to leave unchanged")),
			mcp.WithString("project_id", mcp.Description("Project ID or key to move the instance to; omit to leave unchanged, empty takes it out of its project")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			given := func(name string) *string {
				if v, ok := req.GetArguments()[name].(string); ok {
					return &v
				}
				return nil
			}
			teamID, projectID := given("team_id"), given("project_id")
			if teamID == nil && projectID == nil {
				return mcp.NewToolResultError("give team_id, project_id or both"), nil
			}
			inst, err := moveInstance(ctx, deps.Store, deps.Svc, deps.Authz, req.GetString("id", ""), teamID, projectID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(inst)
		},
	)

	// list_instances
	s.AddTool(
		mcp.NewTool("list_instances",
			mcp.WithDescription("List workflow instances."),
			mcp.WithString("team_id", mcp.Description("Filter by team ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.RequireIdentity(ctx); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			teamID := req.GetString("team_id", "")
			instances, err := deps.Store.ListInstances(ctx, teamID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list instances failed: %v", err)), nil
			}
			instances = deps.Authz.ReadableInstances(ctx, "instance:read", instances)
			return jsonResult(instances)
		},
	)

	// create_work_item
	s.AddTool(
		mcp.NewTool("create_work_item",
			mcp.WithDescription("Create a work item in a workflow instance."),
			mcp.WithString("instance_id", mcp.Required(), mcp.Description("Instance ID or key")),
			mcp.WithString("title", mcp.Required(), mcp.Description("Work item title")),
			mcp.WithString("description", mcp.Description("Work item description")),
			mcp.WithString("assigned_agent_id", mcp.Description("Assigned agent ID")),
			mcp.WithString("priority", mcp.Description("Priority: critical, high, normal, low")),
			mcp.WithString("milestone_id", mcp.Description("Milestone to plan the item in (must accept items of this instance)")),
			mcp.WithString("bucket", mcp.Description("backlog (default) or icebox; icebox items have no milestone")),
			mcp.WithString("before_item_id", mcp.Description("Place right before this item of the same milestone and bucket")),
			mcp.WithString("after_item_id", mcp.Description("Place right after this item of the same milestone and bucket")),
			mcp.WithArray("tags", mcp.WithStringItems(), mcp.Description("Tags, such as docs or security: 1 to 32 letters, digits or hyphens each, at most 10 per item")),
			mcp.WithArray("depends_on", mcp.WithStringItems(), mcp.Description("IDs of the work items this one waits for; each becomes a blocked_by link")),
			mcp.WithString("idempotency_key", mcp.Description("Makes a retry safe: the same key with the same arguments returns the item created first, and with other arguments fails. At most 128 bytes, printable characters only; it counts per caller and instance")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			instanceID := instanceIDOf(ctx, deps.Store, req.GetString("instance_id", ""))
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemCreate, deps.Authz.ResolveInstanceProject(ctx, instanceID)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			title := req.GetString("title", "")
			description := req.GetString("description", "")
			assignedAgentID := deps.Svc.NormalizeAssignee(ctx, req.GetString("assigned_agent_id", ""))
			priorityStr := req.GetString("priority", "")

			inst, err := deps.Store.GetInstance(ctx, instanceID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get instance failed: %v", err)), nil
			}
			dependsOn, err := dependsOnArg(req, "depends_on")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			tags, err := stringsArg(req, "tags")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			// The tool takes no fields, but agents send them anyway.
			fields := jsonArg(req, "fields")
			once, before, err := createOnce(ctx, deps.Store, instanceID, req.GetString("idempotency_key", ""), domain.NewWorkItemRequest{
				Title: title, Description: description, AssignedAgentID: req.GetString("assigned_agent_id", ""),
				Priority: domain.Priority(priorityStr), Fields: fields,
				MilestoneID: req.GetString("milestone_id", ""), Bucket: domain.Bucket(req.GetString("bucket", "")),
				BeforeItemID: req.GetString("before_item_id", ""), AfterItemID: req.GetString("after_item_id", ""),
				Tags: tags, DependsOn: dependsOn,
			})
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("create work item failed: %v", err)), nil
			}
			if before != nil {
				return jsonResult(before)
			}
			tmpl, err := deps.Store.GetTemplate(ctx, inst.TemplateID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get template failed: %v", err)), nil
			}
			if len(tmpl.Steps) == 0 {
				return mcp.NewToolResultError("template has no steps"), nil
			}
			firstStep := tmpl.Steps[0]
			for _, s := range tmpl.Steps {
				if s.Position < firstStep.Position {
					firstStep = s
				}
			}

			priority := domain.Priority(priorityStr)
			if priority == "" {
				priority = domain.PriorityNormal
			}

			_, dependsOn, warnings, err := newItemDependencies(ctx, deps.Store, deps.Authz, fields, dependsOn)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := checkNewItemMilestone(ctx, deps.Store, deps.Authz, instanceID, req.GetString("milestone_id", "")); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if tags, err = domain.CheckedTags(tags); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			w := &domain.WorkItem{
				ID:              NewID("wi"),
				InstanceID:      instanceID,
				Title:           title,
				Description:     description,
				CurrentStepID:   firstStep.ID,
				AssignedAgentID: assignedAgentID,
				Priority:        priority,
				MilestoneID:     req.GetString("milestone_id", ""),
				Bucket:          domain.Bucket(req.GetString("bucket", "")),
				Fields:          enrichRequesterField(ctx, inst, tmpl, nil),
				Tags:            tags,
			}
			placement := &domain.WorkItemPlacement{BeforeItemID: req.GetString("before_item_id", ""), AfterItemID: req.GetString("after_item_id", ""), DependsOn: dependsOn, Once: once}
			if err := placement.Validate(); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if err := workflow.CheckTimedWake(tmpl, w, w.CurrentStepID); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if before, found, err := createItem(ctx, deps.Store, w, placement); err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("create work item failed: %v", err)), nil
			} else if found {
				return jsonResult(before)
			}
			if deps.Svc != nil {
				deps.Svc.ItemCreated(ctx, w)
			}
			created, err := deps.Store.GetWorkItem(ctx, w.ID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get work item failed: %v", err)), nil
			}
			return jsonResultWarn(created, warnings)
		},
	)

	// update_work_item
	s.AddTool(
		mcp.NewTool("update_work_item",
			mcp.WithDescription("Update a work item's title, description, priority, tags, fields or dependencies. What is left out stays as it is."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("title", mcp.Description("Work item title")),
			mcp.WithString("description", mcp.Description("Work item description; an empty string clears it")),
			mcp.WithString("priority", mcp.Description("Priority: critical, high, normal, low")),
			mcp.WithObject("fields_patch", mcp.Description("Keys to merge onto the item's fields; null deletes a key")),
			mcp.WithArray("depends_on", mcp.WithStringItems(), mcp.Description("IDs of work items to add as dependencies (blocked_by links); those the item has stay")),
			mcp.WithArray("tags", mcp.WithStringItems(), mcp.Description("Replaces all tags; an empty list removes them. Not with add_tags or remove_tags")),
			mcp.WithArray("add_tags", mcp.WithStringItems(), mcp.Description("Tags to add: 1 to 32 letters, digits or hyphens each, at most 10 per item")),
			mcp.WithArray("remove_tags", mcp.WithStringItems(), mcp.Description("Tags to remove")),
			mcp.WithArray("remove_depends_on", mcp.WithStringItems(), mcp.Description("IDs of work items to remove as dependencies")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			args := req.GetArguments()
			if args["fields"] != nil {
				return mcp.NewToolResultError("update_work_item takes no fields; use fields_patch"), nil
			}
			patch := &domain.WorkItemPatch{}
			for name, dst := range map[string]**string{"title": &patch.Title, "description": &patch.Description} {
				if v, ok := args[name].(string); ok {
					*dst = &v
				}
			}
			if v, ok := args["priority"].(string); ok {
				p := domain.Priority(v)
				patch.Priority = &p
			}
			if raw := jsonArg(req, "fields_patch"); !domain.IsJSONNull(raw) {
				if err := json.Unmarshal(raw, &patch.FieldsPatch); err != nil {
					return mcp.NewToolResultError("fields_patch must be a JSON object"), nil
				}
			}
			var err error
			if patch.DependsOn, err = dependsOnArg(req, "depends_on"); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if patch.RemoveDependsOn, err = dependsOnArg(req, "remove_depends_on"); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if patch.AddTags, err = stringsArg(req, "add_tags"); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if patch.RemoveTags, err = stringsArg(req, "remove_tags"); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if args["tags"] != nil {
				tags, err := stringsArg(req, "tags")
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				patch.Tags = &tags
			}
			updated, warnings, err := patchWorkItem(ctx, deps.Store, deps.Svc, deps.Authz, id, patch)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResultWarn(updated, warnings)
		},
	)

	// list_work_items
	s.AddTool(
		mcp.NewTool("list_work_items",
			mcp.WithDescription("List work items for an instance in stack order: active milestones by rank (above the cutline), planned milestones, unassigned backlog, icebox; then by item rank. Each item's horizon names its band."),
			mcp.WithString("instance_id", mcp.Required(), mcp.Description("Instance ID or key")),
			mcp.WithString("step_id", mcp.Description("Filter by step ID")),
			mcp.WithString("agent_id", mcp.Description("Filter by agent ID")),
			mcp.WithString("priority", mcp.Description("Filter by priority")),
			mcp.WithArray("tags", mcp.WithStringItems(), mcp.Description("Only items that have all of these tags")),
			mcp.WithString("milestone_id", mcp.Description("Filter by milestone ID")),
			mcp.WithString("bucket", mcp.Description("Filter by bucket: backlog or icebox")),
			mcp.WithString("horizon", mcp.Description("Stack band: active, planned, unassigned, icebox, or all; default: all but the icebox")),
			mcp.WithBoolean("include_icebox", mcp.Description("Add icebox items at the end of the default listing")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			instanceID := instanceIDOf(ctx, deps.Store, req.GetString("instance_id", ""))
			if err := deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveInstanceProject(ctx, instanceID)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			stepID := req.GetString("step_id", "")
			agentID := req.GetString("agent_id", "")
			priorityStr := req.GetString("priority", "")

			tags, err := stringsArg(req, "tags")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if tags, err = tagFilter(tags); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			items, err := deps.Store.ListWorkItemsStacked(ctx, domain.WorkItemFilter{
				Tags:       tags,
				InstanceID: instanceID, StepID: stepID, AgentID: agentID, Priority: domain.Priority(priorityStr),
				MilestoneID: req.GetString("milestone_id", ""), Bucket: domain.Bucket(req.GetString("bucket", "")),
				Horizon: domain.WorkItemHorizon(req.GetString("horizon", "")), IncludeIcebox: req.GetBool("include_icebox", false),
			})
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list work items failed: %v", err)), nil
			}
			return jsonResult(items)
		},
	)

	// get_work_item
	s.AddTool(
		mcp.NewTool("get_work_item",
			mcp.WithDescription("Get a work item by ID including transition history."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			w, err := deps.Store.GetWorkItem(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get work item failed: %v", err)), nil
			}
			history, err := deps.Store.GetTransitionHistory(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get history failed: %v", err)), nil
			}
			result := map[string]any{
				"work_item": w,
				"history":   history,
			}
			return jsonResult(result)
		},
	)

	// transition_work_item
	s.AddTool(
		mcp.NewTool("transition_work_item",
			mcp.WithDescription("Transition a work item to a new step."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("transition_id", mcp.Required(), mcp.Description("Transition ID, or the transition's key within the item's template")),
			mcp.WithString("actor_agent_id", mcp.Description("Only without authentication: the actor. An authenticated caller is always the actor; another name given here is recorded as on_behalf_of.")),
			mcp.WithString("actor_role_id", mcp.Description("Role guards see as actor.role_id. Ignored unless the authenticated caller holds it.")),
			mcp.WithString("reason", mcp.Description("Reason for transition. Required to close an item without publishing.")),
			mcp.WithString("report", mcp.Description("Markdown report sent with the transition, at most 16 KiB. Stored redacted with the history entry; a hand-in's ready-for-review notice shows it. Send your final report with the hand-in.")),
			mcp.WithBoolean("override_work_check", mcp.Description("Skip the check that the item's branch has commits, and new ones if it was sent back. Requires a reason; refused for the item's own worker.")),
			mcp.WithString("override_checks", mcp.Description("Merge although checks on the approved commit have not passed, do not exist yet or cannot be read. The value is the reason and is kept in the audit log; reason does not count. Needs the same permission as the merge.")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			transitionID := req.GetString("transition_id", "")
			actorAgentID := namedActor(ctx, req.GetString("actor_agent_id", ""))
			actorRoleID := req.GetString("actor_role_id", "")
			reason := req.GetString("reason", "")

			var overrideChecks *string
			if _, ok := req.GetArguments()["override_checks"]; ok {
				v := req.GetString("override_checks", "")
				overrideChecks = &v
			}

			updated, err := deps.Svc.TransitionItem(ctx, workflow.TransitionRequest{
				WorkItemID:   id,
				TransitionID: transitionID,
				ActorAgentID: actorAgentID,
				ActorRoleID:  actorRoleID,
				Reason:       reason,
				Report:       req.GetString("report", ""),

				OverrideWorkCheck: req.GetBool("override_work_check", false),
				OverrideChecks:    overrideChecks,
				CallerIDs:         callerIDs(ctx),
				CallerGroups:      callerGroups(ctx),
				Caller:            approverOf(ctx, deps.Svc),
				AuthMethod:        callerAuthMethod(ctx),
				Actor:             actionActor(ctx, deps.Authz, false),
				Authorize: func(ctx context.Context, capability string) error {
					return deps.Authz.Authorize(ctx, capability, deps.Authz.ResolveWorkItemProject(ctx, id))
				},
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(updated)
		},
	)

	// approve_work_item
	s.AddTool(
		mcp.NewTool("approve_work_item",
			mcp.WithDescription("Approve a work item at a gate step, or, with commit, approve the new head of its open GitHub pull request for merging."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("agent_id", mcp.Description("Only without authentication: the approver. An authenticated caller is always the approver; another name given here is recorded as on_behalf_of.")),
			mcp.WithString("comment", mcp.Description("Approval comment")),
			mcp.WithString("commit", mcp.Description("Full SHA of the linked GitHub pull request's current head. Approves that commit for merging; the item keeps its step. Refused for the item's own worker.")),
			mcp.WithString("subject_digest", mcp.Description("subject.digest of GET /v1/items/{id}/gate, as the approver saw it. Required at a gate with an approval subject.")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			agentID := namedActor(ctx, req.GetString("agent_id", ""))
			comment := req.GetString("comment", "")

			if _, ok := req.GetArguments()["commit"]; ok {
				updated, err := deps.Svc.ApproveCommit(ctx, workflow.ApproveCommitRequest{
					WorkItemID: id,
					Commit:     req.GetString("commit", ""),
					AgentID:    agentID,
					CallerIDs:  callerIDs(ctx),
					Comment:    comment,
					AuthMethod: callerAuthMethod(ctx),
					Approver:   approverOf(ctx, deps.Svc),
				})
				if err != nil {
					return mcp.NewToolResultError(err.Error()), nil
				}
				return jsonResult(updated)
			}

			updated, err := deps.Svc.ApproveItem(ctx, workflow.ApproveRequest{
				WorkItemID: id,
				AgentID:    agentID,
				CallerID:   callerID(ctx),
				Comment:    comment,
				AuthMethod: callerAuthMethod(ctx),
				Groups:     callerGroups(ctx),
				Approver:   approverOf(ctx, deps.Svc),
				Actor:      actionActor(ctx, deps.Authz, false),

				SubjectDigest: req.GetString("subject_digest", ""),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(updated)
		},
	)

	// reject_work_item
	s.AddTool(
		mcp.NewTool("reject_work_item",
			mcp.WithDescription("Reject a work item at a gate step."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("agent_id", mcp.Description("Only without authentication: the approver. An authenticated caller is always the approver; another name given here is recorded as on_behalf_of.")),
			mcp.WithString("comment", mcp.Description("Rejection comment")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			agentID := namedActor(ctx, req.GetString("agent_id", ""))
			comment := req.GetString("comment", "")

			updated, err := deps.Svc.RejectItem(ctx, workflow.RejectRequest{
				WorkItemID: id,
				AgentID:    agentID,
				CallerID:   callerID(ctx),
				Comment:    comment,
				AuthMethod: callerAuthMethod(ctx),
				Groups:     callerGroups(ctx),
				Approver:   approverOf(ctx, deps.Svc),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(updated)
		},
	)

	// update_work_item_pr
	s.AddTool(
		mcp.NewTool("update_work_item_pr",
			mcp.WithDescription("Push the work item's public title and body (pr_title and pr_body fields) to its linked open GitHub pull request."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithBoolean("dry_run", mcp.Description("Return the old and new text without changing the pull request")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			res, err := deps.Svc.UpdatePullRequest(ctx, workflow.UpdatePullRequestRequest{
				WorkItemID:   id,
				ActorAgentID: resolveActorFromContext(ctx, ""),
				DryRun:       req.GetBool("dry_run", false),
				Actor:        actionActor(ctx, deps.Authz, false),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(res)
		},
	)

	// close_work_item_pr
	s.AddTool(
		mcp.NewTool("close_work_item_pr",
			mcp.WithDescription("Comment on the work item's linked GitHub pull request and close it without merging. Fails if it is already merged."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("comment", mcp.Required(), mcp.Description("Comment posted publicly on the pull request")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			res, err := deps.Svc.ClosePullRequest(ctx, workflow.ClosePullRequestRequest{
				WorkItemID:   id,
				ActorAgentID: resolveActorFromContext(ctx, ""),
				Comment:      req.GetString("comment", ""),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(res)
		},
	)

	// adopt_pull_request
	s.AddTool(
		mcp.NewTool("adopt_pull_request",
			mcp.WithDescription("Adopt an open upstream (GitHub) pull request that Flow did not open, such as one from Dependabot, as a work item waiting at the merge gate. Nothing is approved: review the pull request, then approve its head commit before merging. Adopting the same pull request again returns the existing item."),
			mcp.WithString("instance_id", mcp.Required(), mcp.Description("Workflow instance ID or key")),
			mcp.WithNumber("pr_number", mcp.Required(), mcp.Description("Pull request number")),
			mcp.WithString("title", mcp.Description("Work item title (default: the pull request title)")),
			mcp.WithString("description", mcp.Description("Work item description (default: a summary; the pull request body is not copied)")),
			mcp.WithString("priority", mcp.Description("Priority: critical, high, normal or low")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			instanceID := instanceIDOf(ctx, deps.Store, req.GetString("instance_id", ""))
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveInstanceProject(ctx, instanceID)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			priority := req.GetString("priority", "")
			switch priority {
			case "", "critical", "high", "normal", "low":
			default:
				return mcp.NewToolResultError("priority must be critical, high, normal or low"), nil
			}
			res, err := deps.Svc.AdoptPullRequest(ctx, workflow.AdoptPullRequestRequest{
				InstanceID:   instanceID,
				PRNumber:     int64(req.GetFloat("pr_number", 0)),
				Title:        req.GetString("title", ""),
				Description:  req.GetString("description", ""),
				Priority:     domain.Priority(priority),
				ActorAgentID: resolveActorFromContext(ctx, ""),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(res)
		},
	)

	// assign_work_item
	s.AddTool(
		mcp.NewTool("assign_work_item",
			mcp.WithDescription("Assign a work item to an agent."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Work item ID")),
			mcp.WithString("agent_id", mcp.Required(), mcp.Description("Agent ID to assign")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := req.GetString("id", "")
			if err := deps.Authz.Authorize(ctx, policy.CapWorkItemTransition, deps.Authz.ResolveWorkItemProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			agentID := req.GetString("agent_id", "")

			w, err := deps.Store.GetWorkItem(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get work item failed: %v", err)), nil
			}
			if deps.Svc != nil {
				if _, err := deps.Svc.EditWorkItem(ctx, w.ID, &domain.WorkItemPatch{AssignedAgentID: &agentID}, resolveActorFromContext(ctx, "")); err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("update work item failed: %v", err)), nil
				}
			} else {
				w.AssignedAgentID = agentID
				if err := deps.Store.UpdateWorkItem(ctx, w); err != nil {
					return mcp.NewToolResultError(fmt.Sprintf("update work item failed: %v", err)), nil
				}
			}
			updated, err := deps.Store.GetWorkItem(ctx, w.ID)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get work item failed: %v", err)), nil
			}
			return jsonResult(updated)
		},
	)

	// get_instance_status
	s.AddTool(
		mcp.NewTool("get_instance_status",
			mcp.WithDescription("Get instance status with work items grouped by step, and the tags in use with counts."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Instance ID or key")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			id := instanceIDOf(ctx, deps.Store, req.GetString("id", ""))
			if err := deps.Authz.Authorize(ctx, "instance:read", deps.Authz.ResolveInstanceProject(ctx, id)); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			inst, err := deps.Store.GetInstance(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("get instance failed: %v", err)), nil
			}
			result := map[string]any{"instance": inst}
			// Work items need work_item:read; instance:read alone gets the
			// instance without them, and is told so.
			if deps.Authz.Authorize(ctx, "work_item:read", deps.Authz.ResolveInstanceProject(ctx, id)) != nil {
				result["work_items_omitted"] = "work items are not shown: work_item:read is required"
				return jsonResult(result)
			}
			items, err := deps.Store.ListWorkItems(ctx, id, "", "", "")
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("list work items failed: %v", err)), nil
			}
			tags, err := deps.Store.CountTags(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(fmt.Sprintf("count tags failed: %v", err)), nil
			}
			result["tag_counts"] = tags
			byStep := make(map[string][]*domain.WorkItem)
			for _, item := range items {
				byStep[item.CurrentStepID] = append(byStep[item.CurrentStepID], item)
			}
			result["by_step"] = byStep
			return jsonResult(result)
		},
	)

	// get_my_project: resolves via audit log for the most recent unreleased claim.
	s.AddTool(
		mcp.NewTool("get_my_project",
			mcp.WithDescription("Look up the project the caller is currently claimed for, or another agent's if the caller may read that project."),
			mcp.WithString("agent_id", mcp.Description("Agent ID; default: the caller")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			agentID, own, err := agentToRead(ctx, deps.Authz, req.GetString("agent_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			events, err := deps.Store.ListAuditEventsByAgent(ctx, agentID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			var projectName string
			for i := len(events) - 1; i >= 0; i-- {
				if events[i].Type == domain.AuditEventAgentClaimed {
					projectName = events[i].Project
					break
				}
				if events[i].Type == domain.AuditEventAgentReleased {
					break
				}
			}
			authErr := deps.Authz.Authorize(ctx, "project:read", deps.Authz.ResolveProjectByName(ctx, projectName))
			if !own && (projectName == "" || errors.Is(authErr, domain.ErrPermissionDenied)) {
				// Do not tell a claim the caller may not read apart from none.
				return mcp.NewToolResultError(fmt.Sprintf("agent %s has no active claim that you may read", agentID)), nil
			}
			if projectName == "" {
				return mcp.NewToolResultError("agent has no active claim"), nil
			}
			if authErr != nil {
				return mcp.NewToolResultError(authErr.Error()), nil
			}
			p, err := deps.Store.GetProjectByName(ctx, projectName)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			v, err := deps.Store.GetVocabulary(ctx, p.VocabularyID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(map[string]any{"project": p, "vocabulary": v})
		},
	)

	// list_my_work_items: indexed by work_items_assigned_agent_idx.
	s.AddTool(
		mcp.NewTool("list_my_work_items",
			mcp.WithDescription("List work items currently assigned to the caller, or those assigned to another agent in the projects the caller may read."),
			mcp.WithString("agent_id", mcp.Description("Agent ID; default: the caller")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			agentID, own, err := agentToRead(ctx, deps.Authz, req.GetString("agent_id", ""))
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if own {
				var project policy.ProjectRef
				if caller, ok := flowauth.IdentityFromContext(ctx); ok {
					project = deps.Authz.resolveCallerProject(ctx, caller)
				}
				if err := deps.Authz.Authorize(ctx, "work_item:read", project); err != nil {
					some, serr := deps.Authz.byInstance(ctx, policy.CapWorkItemRead)
					if serr != nil || len(some) == 0 {
						return mcp.NewToolResultError(err.Error()), nil
					}
					own = false // only those of instances the caller may read
				}
			}
			items, err := deps.Store.ListWorkItemsByAgent(ctx, agentID)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			if !own {
				items = deps.Authz.ReadableWorkItems(ctx, items)
			}
			return jsonResult(items)
		},
	)

	// search_work_items: the cross-project filters of GET /v1/items.
	s.AddTool(
		mcp.NewTool("search_work_items",
			mcp.WithDescription("Search work items across the projects the caller may read, with the filters of GET /v1/items (needs_my_action is the caller's inbox). Returns {items, total}, without items when none match; empty fields are left out. Each item has a pr object when it is linked to a pull request or Combine branch."),
			mcp.WithString("q", mcp.Description("Work item ID (exact or prefix), title or description substring")),
			mcp.WithString("assignee", mcp.Description("Comma-separated: me, unassigned, or a principal or username")),
			mcp.WithBoolean("needs_my_action", mcp.Description("Only open items assigned to the caller or waiting for their approval at a gate that targets them")),
			mcp.WithString("action_kind", mcp.Description("assigned or approval (implies needs_my_action)")),
			mcp.WithString("due_within", mcp.Description("With needs_my_action: only items due within this time from now, such as 24h; overdue items and items without due_at always match")),
			mcp.WithString("project_id", mcp.Description("Comma-separated project IDs or keys")),
			mcp.WithString("instance_id", mcp.Description("Comma-separated instance IDs or keys")),
			mcp.WithString("template_id", mcp.Description("Comma-separated template IDs or keys")),
			mcp.WithString("priority", mcp.Description("Comma-separated: critical, high, normal, low")),
			mcp.WithArray("tags", mcp.WithStringItems(), mcp.Description("Only items that have all of these tags")),
			mcp.WithString("state", mcp.Description("open, closed or all (default open with needs_my_action, else all)")),
			mcp.WithString("step_type", mcp.Description("task or gate")),
			mcp.WithString("step_id", mcp.Description("Comma-separated step IDs or keys")),
			mcp.WithString("sort", mcp.Description("updated_desc (default), priority_desc, created_desc or due_asc")),
			mcp.WithString("pr_repo", mcp.Description("Comma-separated repositories of the item's pr link: forge repo (owner/name) or Combine repo")),
			mcp.WithString("pr_number", mcp.Description("Comma-separated pull request numbers of the item's pr link")),
			mcp.WithBoolean("has_pr", mcp.Description("Only items with a pr link (a GitHub pull request, or a Combine branch before publish)")),
			mcp.WithString("subject_kind", mcp.Description("Only items at a gate whose saved approval subject has exactly this kind")),
			mcp.WithArray("subject_action", mcp.WithStringItems(), mcp.Description("<key>:<value> entries (at most 8): only items at a gate whose saved approval subject has all of these action inputs")),
			mcp.WithArray("include", mcp.WithStringItems(), mcp.Description("Optional parts to add to each item: subject (what an approval at its gate is for)")),
			mcp.WithNumber("limit", mcp.Description("Maximum number of items (default 15, at most 200)")),
			mcp.WithNumber("offset", mcp.Description("Number of matching items to skip")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.RequireIdentity(ctx); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			tags, err := stringsArg(req, "tags")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			subjectAction, err := stringsArg(req, "subject_action")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			include, err := stringsArg(req, "include")
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			res, err := newItemSearcher(deps.Store, deps.Svc, deps.Authz).search(ctx, itemSearchParams{
				SubjectKind: req.GetString("subject_kind", ""), SubjectAction: subjectAction, Include: include,
				Tags: tags,
				Q:    req.GetString("q", ""), Assignee: req.GetString("assignee", ""),
				NeedsMyAction: req.GetBool("needs_my_action", false), ActionKind: req.GetString("action_kind", ""),
				DueWithin: req.GetString("due_within", ""),
				ProjectID: req.GetString("project_id", ""), InstanceID: req.GetString("instance_id", ""),
				TemplateID: req.GetString("template_id", ""), Priority: req.GetString("priority", ""),
				State: req.GetString("state", ""), StepType: req.GetString("step_type", ""),
				StepID: req.GetString("step_id", ""), Sort: req.GetString("sort", ""),
				PRRepo: req.GetString("pr_repo", ""), PRNumber: req.GetString("pr_number", ""),
				HasPR: req.GetBool("has_pr", false),
				Limit: req.GetInt("limit", searchDefaultLimit), Offset: req.GetInt("offset", 0),
			})
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			raw, err := wire.Marshal(res)
			if err != nil {
				return nil, fmt.Errorf("marshal result: %w", err)
			}
			return mcp.NewToolResultText(string(raw)), nil
		},
	)

	// get_vocabulary
	s.AddTool(
		mcp.NewTool("get_vocabulary",
			mcp.WithDescription("Get a vocabulary by ID or key, including its event catalogue."),
			mcp.WithString("id", mcp.Required(), mcp.Description("Vocabulary ID or key")),
		),
		func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if err := deps.Authz.Authorize(ctx, "vocabulary:read", policy.ProjectRef{}); err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			id := vocabularyIDOf(ctx, deps.Store, req.GetString("id", ""))
			v, err := deps.Store.GetVocabulary(ctx, id)
			if err != nil {
				return mcp.NewToolResultError(err.Error()), nil
			}
			return jsonResult(v)
		},
	)

	registerMilestoneTools(s, deps)
	registerCommentTools(s, deps)
	registerHoldTools(s, deps)
	registerWorkerJobTools(s, deps)
	registerWorkerResourceTools(s, deps)
	registerRuntimeSettingsTools(s, deps)
	registerPreferenceTools(s, deps)
}
