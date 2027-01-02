// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"encoding/json"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// --- shared input ---

type IDPathInput struct {
	ID string `path:"id" doc:"Resource ID (projects, vocabularies, templates and instances also take their key)"`
}

// --- templates ---

type templateResponse struct {
	ID          string          `json:"id"`
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     int             `json:"version"`
	UIConfig    json.RawMessage `json:"ui_config"`
	Protected   bool            `json:"protected,omitempty" doc:"Only policy:operate may change it"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

type stepResponse struct {
	ID         string                `json:"id"`
	TemplateID string                `json:"template_id"`
	Key        string                `json:"key"`
	Name       string                `json:"name"`
	Type       string                `json:"type"`
	Position   int                   `json:"position"`
	Approval   *stepApprovalResponse `json:"approval,omitempty"`
	TimedWake  *domain.StepTimedWake `json:"timed_wake,omitempty"`
}

type stepApprovalResponse struct {
	Mode              string `json:"mode"`
	RequiredApprovers int    `json:"required_approvers"`
	ApproverRoleID    string `json:"approver_role_id"`
	RejectionStepID   string `json:"rejection_step_id,omitempty"`
	NoSelfApproval    bool   `json:"no_self_approval,omitempty"`

	Subject *domain.GateSubjectConfig `json:"subject,omitempty" doc:"Ties approvals to one exact action, saved when an item enters the gate"`

	RequireSignature      bool `json:"require_signature,omitempty" doc:"Refuse approvals and rejections without a signature. Flow only checks that there is one, never that it is valid."`
	AllowNonApproverClose bool `json:"allow_non_approver_close,omitempty" doc:"Let callers with work_item:transition but without approver_role_id take a close_without_publishing transition from the gate to a terminal step, with a reason"`

	HumanOnly        bool     `json:"human_only,omitempty" doc:"Only a person who signed in themselves may approve or reject. No policy grant replaces that."`
	AllowedApprovers []string `json:"allowed_approvers,omitempty" doc:"Only these principals or usernames may approve or reject, in any letter case"`
}

type transitionResponse struct {
	ID             string `json:"id"`
	TemplateID     string `json:"template_id"`
	Key            string `json:"key"`
	Name           string `json:"name"`
	FromStepID     string `json:"from_step_id"`
	ToStepID       string `json:"to_step_id"`
	Guard          string `json:"guard,omitempty"`
	RequiredRoleID string `json:"required_role_id,omitempty"`
}

type integrationHookIO struct {
	ID           string          `json:"id,omitempty"`
	TemplateID   string          `json:"template_id,omitempty"`
	TransitionID string          `json:"transition_id"`
	Event        string          `json:"event,omitempty"`
	AdapterType  string          `json:"adapter_type"`
	Action       string          `json:"action"`
	Config       json.RawMessage `json:"config,omitempty"`
}

type integrationConfigIO struct {
	ID          string          `json:"id,omitempty"`
	InstanceID  string          `json:"instance_id,omitempty"`
	AdapterType string          `json:"adapter_type"`
	Config      json.RawMessage `json:"config"`
}

type externalLinkResponse struct {
	ID          string `json:"id"`
	WorkItemID  string `json:"work_item_id"`
	ServiceType string `json:"service_type"`
	Adapter     string `json:"adapter"`
	ExternalID  string `json:"external_id"`
	URL         string `json:"url,omitempty"`

	RequiredApproval bool `json:"required_approval,omitempty" doc:"The blocked item waits for the approval of the blocking one, not only for its end"`
}

type templateDetailResponse struct {
	ID               string               `json:"id"`
	Key              string               `json:"key"`
	Name             string               `json:"name"`
	Description      string               `json:"description"`
	Version          int                  `json:"version"`
	Steps            []stepResponse       `json:"steps"`
	Transitions      []transitionResponse `json:"transitions"`
	IntegrationHooks []integrationHookIO  `json:"integration_hooks,omitempty"`
	UIConfig         json.RawMessage      `json:"ui_config"`
	Protected        bool                 `json:"protected,omitempty" doc:"Only policy:operate may change it"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`

	// Slots and StarterRules are set by GET /v1/templates/{id} only.
	Slots        []templateSlotResponse `json:"slots,omitempty" doc:"What an imported workflow lets the fort choose, in its own words (GET /v1/templates/{id} only). The template has slot:<key> where a slot is still empty."`
	StarterRules []domain.InstanceRule  `json:"starter_rules,omitempty" doc:"Rules that an imported workflow suggests for an instance, with slot:<key> for what has to be chosen (GET /v1/templates/{id} only). Flow runs none of them by itself."`
}

// templateSlotResponse is a workfort.flow.v1.WorkflowBundleSlot.
type templateSlotResponse struct {
	Key         string `json:"key"`
	Kind        string `json:"kind" doc:"role, agent, channel or job"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	Optional    bool   `json:"optional,omitempty" doc:"The workflow also works while it is empty"`
}

type TemplateOutput struct {
	Body templateDetailResponse
}

type TemplateListOutput struct {
	Body []templateResponse
}

type CreateTemplateInput struct {
	ConfigApplyParam
	Body struct {
		Name        string          `json:"name" doc:"Template name" minLength:"1"`
		Key         string          `json:"key,omitempty" doc:"Stable key, unique among templates: lowercase letters, digits, '-' and '_'. Derived from the name if omitted."`
		Description string          `json:"description,omitempty" doc:"Template description"`
		UIConfig    json.RawMessage `json:"ui_config,omitempty" doc:"Opaque client-owned UI configuration (JSON object or null)"`
		Protected   bool            `json:"protected,omitempty" doc:"Lets only policy:operate change it from then on; setting it needs that too"`
	}
}

type PatchTemplateInput struct {
	ID string `path:"id"`
	ConfigApplyParam
	Body struct {
		Name        string `json:"name,omitempty" doc:"Template name"`
		Key         string `json:"key,omitempty" doc:"New stable key. Omit to keep the current one."`
		Description string `json:"description,omitempty" doc:"Template description"`
		// ClearDescription empties the description (an empty description
		// leaves it unchanged).
		ClearDescription bool `json:"clear_description,omitempty" doc:"Set to true to empty the description"`
		// Steps, when non-nil, REPLACES the template's step set.
		// Each Step's TemplateID is overwritten with the URL path's id.
		// Mirrors store.UpdateTemplate's replace-on-write semantics.
		Steps []stepInput `json:"steps,omitempty"`
		// Transitions, when non-nil, REPLACES the template's transition
		// set. Each Transition's TemplateID is overwritten with the
		// URL path's id.
		Transitions []transitionInput `json:"transitions,omitempty"`
		// IntegrationHooks, when non-nil, REPLACES the template's hook set.
		IntegrationHooks []integrationHookIO `json:"integration_hooks,omitempty"`
		// UIConfig: omitted leaves it unchanged, null clears it, an
		// object replaces it.
		UIConfig  json.RawMessage `json:"ui_config,omitempty" doc:"Opaque client-owned UI configuration: a JSON object, or null to clear. Omit to leave unchanged."`
		Protected *bool           `json:"protected,omitempty" doc:"Lets only policy:operate change it while true; changing the mark needs that too. Omit to leave unchanged."`
	}
}

// stepInput is the request-shape of Step.
type stepInput struct {
	ID       string             `json:"id" doc:"Step ID (client-supplied)"`
	Key      string             `json:"key" doc:"Step key (unique within template)"`
	Name     string             `json:"name" doc:"Step display name"`
	Type     string             `json:"type" enum:"task,gate" doc:"Step type"`
	Position int                `json:"position" doc:"Display order"`
	Approval *stepApprovalInput `json:"approval,omitempty"`
	// TimedWake arms a one-shot wake of an item while it is at the step.
	TimedWake *domain.StepTimedWake `json:"timed_wake,omitempty" doc:"Arm a one-shot wake at the time held in a work item field (at_field; RFC 3339, or YYYY-MM-DD with default_time_utc HH:MM) while the item is at this step"`
}

type stepApprovalInput struct {
	Mode              string `json:"mode" enum:"any,unanimous"`
	RequiredApprovers int    `json:"required_approvers"`
	ApproverRoleID    string `json:"approver_role_id"`
	RejectionStepID   string `json:"rejection_step_id,omitempty"`
	NoSelfApproval    bool   `json:"no_self_approval,omitempty"`

	Subject *domain.GateSubjectConfig `json:"subject,omitempty" doc:"Ties approvals to one exact action, saved when an item enters the gate"`

	RequireSignature      bool `json:"require_signature,omitempty" doc:"Refuse approvals and rejections without a signature. Flow only checks that there is one, never that it is valid."`
	AllowNonApproverClose bool `json:"allow_non_approver_close,omitempty" doc:"Let callers with work_item:transition but without approver_role_id take a close_without_publishing transition from the gate to a terminal step, with a reason"`

	HumanOnly        bool     `json:"human_only,omitempty" doc:"Only a person who signed in themselves may approve or reject. No policy grant replaces that."`
	AllowedApprovers []string `json:"allowed_approvers,omitempty" doc:"Only these principals or usernames may approve or reject, in any letter case"`
}

type transitionInput struct {
	ID             string `json:"id" doc:"Transition ID (client-supplied)"`
	Key            string `json:"key" doc:"Transition key"`
	Name           string `json:"name" doc:"Display name"`
	FromStepID     string `json:"from_step_id" doc:"Source step ID"`
	ToStepID       string `json:"to_step_id" doc:"Destination step ID"`
	Guard          string `json:"guard,omitempty" doc:"CEL guard expression"`
	RequiredRoleID string `json:"required_role_id,omitempty"`
}

// --- instances ---

type instanceResponse struct {
	ID                 string                `json:"id"`
	Key                string                `json:"key"`
	TemplateID         string                `json:"template_id"`
	TemplateVersion    int                   `json:"template_version"`
	TeamID             string                `json:"team_id"`
	Lead               string                `json:"lead,omitempty" doc:"Hive agent ID of the agent that answers for the instance's gates and reviews; Flow wakes it when an item enters one"`
	ProjectID          string                `json:"project_id,omitempty"`
	Name               string                `json:"name"`
	Status             string                `json:"status"`
	IntegrationConfigs []integrationConfigIO `json:"integration_configs,omitempty"`
	UIConfig           json.RawMessage       `json:"ui_config"`
	Rules              []domain.InstanceRule `json:"rules,omitempty" doc:"Instance rules (the release_hook integration config runs as a built-in rule preset and is not listed)"`
	AcceptsItemsFrom   []string              `json:"accepts_items_from,omitempty" doc:"Keys of the instances whose rules may create items in this one"`
	MaxWIP             int                   `json:"max_wip" doc:"How many items may be active (past the first step and not at a final one) at once; 0 is no limit"`
	Protected          bool                  `json:"protected,omitempty" doc:"Only policy:operate may change it"`
	CreatedAt          time.Time             `json:"created_at"`
	UpdatedAt          time.Time             `json:"updated_at"`
	TagCounts          *[]domain.TagCount    `json:"tag_counts,omitempty" doc:"Tags in use on the instance's items, closed ones included, with how many items have each, the most used first (GET /v1/instances/{id} only; needs work_item:read)"`
	Warnings           []string              `json:"warnings,omitempty" doc:"Problems with the instance's setup, such as gate steps without a lead (not in lists)"`
}

type InstanceOutput struct {
	Body instanceResponse
}

type InstanceListOutput struct {
	Body []instanceResponse
}

type ListInstancesInput struct {
	TeamID string `query:"team_id" doc:"Filter by team ID"`
}

type CreateInstanceInput struct {
	ConfigApplyParam
	Body struct {
		TemplateID         string                `json:"template_id" doc:"Template ID or key" minLength:"1"`
		TeamID             string                `json:"team_id" doc:"Team ID" minLength:"1"`
		Lead               string                `json:"lead,omitempty" doc:"Hive agent ID of the agent to wake when an item enters a gate or review step"`
		ProjectID          string                `json:"project_id,omitempty" doc:"Project ID or key (optional — links instance to a project)"`
		Name               string                `json:"name" doc:"Instance name" minLength:"1"`
		Key                string                `json:"key,omitempty" doc:"Stable key, unique among instances: lowercase letters, digits, '-' and '_'. Derived from the name if omitted."`
		IntegrationConfigs []integrationConfigIO `json:"integration_configs,omitempty" doc:"Adapter integration configs"`
		UIConfig           json.RawMessage       `json:"ui_config,omitempty" doc:"Opaque client-owned UI configuration (JSON object or null)"`
		Rules              []domain.InstanceRule `json:"rules,omitempty" doc:"Instance rules: when a trigger happens and the filter passes, run the actions"`
		AcceptsItemsFrom   []string              `json:"accepts_items_from,omitempty" doc:"Keys of the instances whose rules may create items in this one"`
		MaxWIP             int                   `json:"max_wip,omitempty" minimum:"0" maximum:"2147483647" doc:"How many items may be active (past the first step and not at a final one) at once; 0 is no limit. Starting one more is refused with 409."`
		Protected          bool                  `json:"protected,omitempty" doc:"Lets only policy:operate change it from then on; setting it needs that too"`
	}
}

type PatchInstanceInput struct {
	ID string `path:"id"`
	ConfigApplyParam
	Body struct {
		Name               string                `json:"name,omitempty" doc:"Instance name"`
		TeamID             *string               `json:"team_id,omitempty" doc:"Team ID to move the instance to; omit to leave unchanged"`
		ProjectID          *string               `json:"project_id,omitempty" doc:"Project ID or key to move the instance to; omit to leave unchanged, empty takes it out of its project"`
		Key                string                `json:"key,omitempty" doc:"New stable key. Omit to keep the current one."`
		Status             string                `json:"status,omitempty" doc:"Status" enum:"active,paused,completed,archived"`
		IntegrationConfigs []integrationConfigIO `json:"integration_configs,omitempty" doc:"Replacement adapter integration configs"`
		UIConfig           json.RawMessage       `json:"ui_config,omitempty" doc:"Opaque client-owned UI configuration: a JSON object, or null to clear. Omit to leave unchanged."`
		Lead               *string               `json:"lead,omitempty" doc:"Hive agent ID of the agent to wake when an item enters a gate or review step; omit to leave unchanged, empty removes it"`
		// Rules and AcceptsItemsFrom: omitted leaves them unchanged, a
		// list (even empty) replaces them.
		Rules            *[]domain.InstanceRule `json:"rules,omitempty" doc:"Replacement instance rules; omit to leave unchanged, [] removes them"`
		AcceptsItemsFrom *[]string              `json:"accepts_items_from,omitempty" doc:"Replacement accepts_items_from; omit to leave unchanged"`
		MaxWIP           *int                   `json:"max_wip,omitempty" minimum:"0" maximum:"2147483647" doc:"How many items may be active at once; 0 is no limit, omit to leave unchanged. Items already active stay."`
		Protected        *bool                  `json:"protected,omitempty" doc:"Lets only policy:operate change it while true; changing the mark needs that too. Omit to leave unchanged."`
	}
}

// ruleRunResponse is one run of an instance rule.
type ruleRunResponse struct {
	ID        string    `json:"id"`
	RuleKey   string    `json:"rule_key"`
	EventID   string    `json:"event_id"`
	Trigger   string    `json:"trigger"`
	Status    string    `json:"status" enum:"pending,succeeded,failed"`
	Attempts  int       `json:"attempts"`
	Error     string    `json:"error,omitempty"`
	Warnings  []string  `json:"warnings,omitempty" doc:"What went wrong in a run that succeeded all the same"`
	Retries   int       `json:"retries,omitempty" doc:"How often the run was retried by hand"`
	Depth     int       `json:"depth"`
	ItemIDs   []string  `json:"item_ids,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type ListRuleRunsInput struct {
	ID    string `path:"id" doc:"Instance ID or key"`
	Limit int    `query:"limit" minimum:"0" maximum:"500" doc:"Most recent runs to return (default 100)"`
}

type RetryRuleRunInput struct {
	ID    string `path:"id" doc:"Instance ID or key"`
	RunID string `path:"run_id" doc:"Rule run ID, as listed by list-rule-runs"`
}

type RuleRunListOutput struct {
	Body []ruleRunResponse
}

// --- work items ---

type workItemResponse struct {
	ID              string                 `json:"id"`
	InstanceID      string                 `json:"instance_id"`
	Title           string                 `json:"title"`
	Description     string                 `json:"description"`
	CurrentStepID   string                 `json:"current_step_id"`
	AssignedAgentID string                 `json:"assigned_agent_id,omitempty"`
	Priority        string                 `json:"priority"`
	Fields          json.RawMessage        `json:"fields,omitempty"`
	ApprovedCommit  string                 `json:"approved_commit,omitempty" doc:"The only pull request head Flow may merge (read-only; set by approval)"`
	Tags            []string               `json:"tags,omitempty" doc:"Tags, sorted; left out when there are none"`
	ExternalLinks   []externalLinkResponse `json:"external_links,omitempty"`
	MilestoneID     string                 `json:"milestone_id,omitempty" doc:"Milestone the item is planned in; empty when unassigned"`
	Bucket          string                 `json:"bucket" doc:"backlog or icebox" enum:"backlog,icebox"`
	Rank            int64                  `json:"rank" doc:"Order within the item's milestone and bucket, ascending"`
	Horizon         string                 `json:"horizon,omitempty" doc:"Stack band in instance listings: active (above the cutline), planned, unassigned, completed or icebox"`
	// Sharkfin is set by GET /v1/items/{id} only.
	Sharkfin *sharkfinLinkResponse `json:"sharkfin,omitempty" doc:"Linked Sharkfin message (GET /v1/items/{id} only), for an Open in Sharkfin link"`
	// CanWrite is set by GET /v1/items/{id} only.
	CanWrite *bool `json:"can_write,omitempty" doc:"Whether the caller may change the item (GET /v1/items/{id} only); a gate may still refuse its approval"`
	// CanComment is set by GET /v1/items/{id} only.
	CanComment *bool `json:"can_comment,omitempty" doc:"Whether the caller may comment on the item and attach files (GET /v1/items/{id} only)"`
	// BlockedBy is set by GET /v1/items/{id} only.
	BlockedBy *[]string `json:"blocked_by,omitempty" doc:"IDs of the open items blocking this one (GET /v1/items/{id} only)"`
	// Warnings is set when an item is created or updated.
	Warnings  []string  `json:"warnings,omitempty" doc:"On create and update: parts of the request that Flow stored but ignores"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type historyResponse struct {
	ID           string    `json:"id"`
	WorkItemID   string    `json:"work_item_id"`
	FromStepID   string    `json:"from_step_id"`
	ToStepID     string    `json:"to_step_id"`
	TransitionID string    `json:"transition_id"`
	TriggeredBy  string    `json:"triggered_by" doc:"Who made the transition: the authenticated caller, or an internal actor"`
	OnBehalfOf   string    `json:"on_behalf_of,omitempty" doc:"Another actor the client named; not verified"`
	Reason       string    `json:"reason,omitempty"`
	Report       string    `json:"report,omitempty" doc:"Markdown report sent with the transition (a worker's hand-in report), redacted of known secret shapes"`
	Timestamp    time.Time `json:"timestamp"`

	PrincipalKind string `json:"principal_kind,omitempty" doc:"Kind of principal: user, agent, service or external; empty when unknown"`
	Principal     string `json:"principal,omitempty" doc:"The authenticated principal who caused the transition, or who merged the pull request through Flow; empty for rules, schedules and other internal actors"`
}

type workItemDetailResponse struct {
	workItemResponse
	History []historyResponse `json:"history,omitempty"`
}

type WorkItemOutput struct {
	Body workItemResponse
}

type WorkItemListOutput struct {
	Body []workItemResponse
}

type WorkItemDetailOutput struct {
	Body workItemDetailResponse
}

type WorkItemHistoryOutput struct {
	Body []historyResponse
}

type ListWorkItemsInput struct {
	ID       string `path:"id" doc:"Instance ID"`
	StepID   string `query:"step_id" doc:"Filter by step ID"`
	AgentID  string `query:"agent_id" doc:"Filter by agent ID"`
	Priority string `query:"priority" doc:"Filter by priority"`
	// Tag is repeated or comma-separated.
	Tag []string `query:"tag,explode" doc:"Only items with this tag; several (repeated or comma-separated) mean all of them"`
	// Planning filters; items come in the default stack order: active
	// milestones by position, the active cutline, planned milestones by
	// position, unassigned backlog, icebox; then by rank.
	MilestoneID   string `query:"milestone_id" doc:"Filter by milestone ID"`
	Bucket        string `query:"bucket" doc:"Filter by bucket" enum:"backlog,icebox,"`
	Horizon       string `query:"horizon" doc:"Stack band: active, planned, unassigned, icebox, or all (every band including the icebox); default: all but the icebox" enum:"active,planned,unassigned,icebox,all,"`
	IncludeIcebox bool   `query:"include_icebox" doc:"Add icebox items at the end of the default listing"`
}

type CreateWorkItemInput struct {
	ID   string `path:"id" doc:"Instance ID"`
	Body struct {
		Title           string          `json:"title" doc:"Work item title" minLength:"1"`
		Description     string          `json:"description,omitempty" doc:"Work item description"`
		AssignedAgentID string          `json:"assigned_agent_id,omitempty" doc:"Assigned agent ID"`
		Priority        string          `json:"priority,omitempty" doc:"Priority" enum:"critical,high,normal,low"`
		Fields          json.RawMessage `json:"fields,omitempty" doc:"Structured metadata fields"`
		MilestoneID     string          `json:"milestone_id,omitempty" doc:"Milestone to plan the item in (must accept items of this instance)"`
		Bucket          string          `json:"bucket,omitempty" doc:"backlog (default) or icebox; icebox items have no milestone" enum:"backlog,icebox"`
		Rank            *int64          `json:"rank,omitempty" doc:"Explicit rank; default: last in its milestone and bucket"`
		BeforeItemID    string          `json:"before_item_id,omitempty" doc:"Place right before this item of the same milestone and bucket"`
		AfterItemID     string          `json:"after_item_id,omitempty" doc:"Place right after this item of the same milestone and bucket"`
		Tags            []string        `json:"tags,omitempty" doc:"Tags, at most 10: 1 to 32 letters, digits or hyphens each; stored in lowercase"`
		DependsOn       []string        `json:"depends_on,omitempty" doc:"IDs of the work items this one waits for; each becomes a blocked_by link. Needs work_item:read on them. A depends_on key in fields is taken the same way and not stored."`
		// Checked by the handler, which answers 400.
		IdempotencyKey string `json:"idempotency_key,omitempty" doc:"Makes a retry safe: at most 128 bytes, printable characters only. It counts per caller and instance. The same key with the same request answers 200 with the item created first, and with another request 409; neither creates an item."`
	}
}

// CreateWorkItemOutput has status 201 for a new work item and 200 when the same
// request with the same idempotency key already created it.
type CreateWorkItemOutput struct {
	Status int
	Body   workItemResponse
}

type PatchWorkItemInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		Title           *string                    `json:"title,omitempty" doc:"Work item title (must not be empty or whitespace when provided)"`
		Description     *string                    `json:"description,omitempty" doc:"Work item description (empty string clears it; omit to leave unchanged)"`
		AssignedAgentID *string                    `json:"assigned_agent_id,omitempty" doc:"Assigned agent ID (empty string to unassign)"`
		Priority        *string                    `json:"priority,omitempty" doc:"Priority" enum:"critical,high,normal,low"`
		Fields          json.RawMessage            `json:"fields,omitempty" doc:"Custom fields (replaces the whole object; mutually exclusive with fields_patch)"`
		FieldsPatch     map[string]json.RawMessage `json:"fields_patch,omitempty" doc:"Per-key merge onto existing fields; a null value deletes the key (mutually exclusive with fields)"`
		// ExpectedUpdatedAt enables optimistic concurrency: the update
		// is refused with 409 when it does not match the stored item.
		ExpectedUpdatedAt *time.Time `json:"expected_updated_at,omitempty" doc:"Optimistic concurrency guard: the item's current updated_at; a mismatch returns 409 Conflict without changes"`
		MilestoneID       *string    `json:"milestone_id,omitempty" doc:"Milestone to plan the item in (moves it to the backlog); empty string unassigns it"`
		Bucket            *string    `json:"bucket,omitempty" doc:"backlog or icebox; icebox removes the item from its milestone" enum:"backlog,icebox"`
		Rank              *int64     `json:"rank,omitempty" doc:"Explicit rank"`
		BeforeItemID      string     `json:"before_item_id,omitempty" doc:"Place right before this item of the same milestone and bucket"`
		AfterItemID       string     `json:"after_item_id,omitempty" doc:"Place right after this item of the same milestone and bucket"`
		DependsOn         []string   `json:"depends_on,omitempty" doc:"IDs of work items to add as dependencies (blocked_by links); those the item has stay. Needs work_item:read on them. A depends_on key in fields or fields_patch is taken the same way and not stored."`
		RemoveDependsOn   []string   `json:"remove_depends_on,omitempty" doc:"IDs of work items to remove as dependencies; 422 if the item does not depend on one"`
		Tags              *[]string  `json:"tags,omitempty" doc:"Replaces all tags; [] removes them. Not with add_tags or remove_tags."`
		AddTags           []string   `json:"add_tags,omitempty" doc:"Tags to add; an item has at most 10, each 1 to 32 letters, digits or hyphens, stored in lowercase"`
		RemoveTags        []string   `json:"remove_tags,omitempty" doc:"Tags to remove; one the item doesn't have is ignored"`
	}
}

type TransitionWorkItemInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		TransitionID string `json:"transition_id" doc:"Transition ID, or the transition's key within the item's template" minLength:"1"`
		ActorAgentID string `json:"actor_agent_id,omitempty" doc:"Only without authentication: the actor. An authenticated caller is always the actor; another name given here is recorded as on_behalf_of."`
		ActorRoleID  string `json:"actor_role_id,omitempty" doc:"Role guards see as actor.role_id. Ignored unless the authenticated caller holds it."`
		Reason       string `json:"reason,omitempty" doc:"Reason for transition. Required to close an item without publishing."`
		Report       string `json:"report,omitempty" doc:"Markdown report sent with the transition, at most 16 KiB (longer is refused with 422). Stored redacted of known secret shapes with the history entry; a hand-in's ready-for-review notice shows it."`

		OverrideWorkCheck bool    `json:"override_work_check,omitempty" doc:"Skip the check that the item's branch has commits, and new ones if it was sent back. Requires a reason; refused for the item's own worker."`
		OverrideChecks    *string `json:"override_checks,omitempty" doc:"Merge although checks on the approved commit have not passed, do not exist yet or cannot be read. The value is the reason and is kept in the audit log; reason does not count. Needs the same permission as the merge."`
	}
}

type ApproveWorkItemInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		AgentID string  `json:"agent_id,omitempty" doc:"Only without authentication: the approver. An authenticated caller is always the approver; another name given here is recorded as on_behalf_of."`
		Comment string  `json:"comment,omitempty" doc:"Approval comment"`
		Commit  *string `json:"commit,omitempty" doc:"Full SHA of the linked GitHub PR's current head. Approves that commit for merging while the PR is open, instead of approving a gate step; the item keeps its step. Refused for the item's own worker."`
		// FieldsPatch is merged onto the item's fields with the approval,
		// before the item advances.
		FieldsPatch map[string]json.RawMessage `json:"fields_patch,omitempty" doc:"Per-key merge onto the item's fields (a null value deletes the key), applied with the approval before the item advances, so the next step sees them (e.g. its timed_wake). Not with commit."`
		// TransitionID picks the gate's outgoing transition the
		// approval takes.
		TransitionID string `json:"transition_id,omitempty" doc:"Outgoing transition of the gate step the approval takes once the threshold is met (not the rejection branch); its guard must pass for the approver. Not with commit."`
		// SubjectDigest is the digest of the subject the approver saw.
		SubjectDigest string `json:"subject_digest,omitempty" doc:"subject.digest of GET /v1/items/{id}/gate, as the approver saw it. Required at a gate with an approval subject; another one is refused with 409."`
		// Signature is a flowv1.ApprovalSignature.
		Signature json.RawMessage `json:"signature,omitempty" doc:"The signature the approver's device made: key_id, algorithm, statement and signature (the last two base64). Stored and returned unchanged, never verified. Required at a gate with require_signature."`
		// FirstCommit: see workflow.ApproveRequest.
		FirstCommit string `json:"first_commit,omitempty" doc:"At a gate that publishes: the full SHA of the reviewed commit, which may then become the first commit of the default branch of a new, empty upstream repository. No pull request is opened. Refused for a fork, and once the repository has a branch. Not with commit."`
	}
}

type RejectWorkItemInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		AgentID string `json:"agent_id,omitempty" doc:"Only without authentication: the approver. An authenticated caller is always the approver; another name given here is recorded as on_behalf_of."`
		Comment string `json:"comment,omitempty" doc:"Rejection comment"`
		// Signature is a flowv1.ApprovalSignature.
		Signature json.RawMessage `json:"signature,omitempty" doc:"The signature the approver's device made: key_id, algorithm, statement and signature (the last two base64). Stored and returned unchanged, never verified. Required at a gate with require_signature."`
	}
}

type ExternalLinkListOutput struct {
	Body []externalLinkResponse
}

type ExternalLinkOutput struct {
	Body externalLinkResponse
}

type UpsertExternalLinkInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		ServiceType string `json:"service_type" doc:"External object type (issue, pull_request, branch); with adapter flow: blocks, blocked_by, required_approval (blocked_by until the other item is approved) or related" minLength:"1"`
		Adapter     string `json:"adapter" doc:"Forge adapter name (combine, github)" minLength:"1"`
		ExternalID  string `json:"external_id" doc:"External identifier (e.g. owner/repo#42)" minLength:"1"`
		URL         string `json:"url,omitempty" doc:"Canonical web URL"`
	}
}

type DeleteExternalLinkInput struct {
	ID          string `path:"id" doc:"Work item ID"`
	Adapter     string `query:"adapter" required:"true" minLength:"1" doc:"Adapter name of the link (flow, combine, github)"`
	ServiceType string `query:"service_type" required:"true" minLength:"1" doc:"Type of the link (blocks, blocked_by, related, pull_request, ...)"`
	ExternalID  string `query:"external_id" required:"true" minLength:"1" doc:"External identifier of the link; for adapter flow, the other work item's ID"`
}

type UpdateWorkItemPRInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		DryRun bool `json:"dry_run,omitempty" doc:"Return the old and new text without changing the pull request"`
	}
}

type UpdateWorkItemPROutput struct {
	Body *workflow.PullRequestUpdate
}

type CloseWorkItemPRInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		Comment string `json:"comment" doc:"Comment posted publicly on the pull request before closing it" minLength:"1"`
	}
}

type CloseWorkItemPROutput struct {
	Body *workflow.PullRequestClose
}

type AdoptPullRequestInput struct {
	ID   string `path:"id" doc:"Instance ID or key"`
	Body struct {
		PRNumber    int64  `json:"pr_number" doc:"Number of the open upstream (GitHub) pull request" minimum:"1"`
		Title       string `json:"title,omitempty" doc:"Work item title (default: the pull request title)"`
		Description string `json:"description,omitempty" doc:"Work item description (default: a summary of the pull request; its body is not copied)"`
		Priority    string `json:"priority,omitempty" doc:"Priority" enum:"critical,high,normal,low"`
	}
}

type AdoptPullRequestOutput struct {
	// Status is 201 for a new work item and 200 when the pull request was
	// already adopted.
	Status int
	Body   struct {
		WorkItem       workItemResponse `json:"work_item"`
		AlreadyAdopted bool             `json:"already_adopted"`
	}
}

type SyncWorkItemOutput struct {
	Body struct {
		WorkItem     workItemResponse `json:"work_item"`
		Transitioned bool             `json:"transitioned"`
		// NexusJobs sum up the item's Nexus jobs, when it has any (then the
		// sync is of them, not of a GitHub PR).
		NexusJobs []domain.NexusJobSummary `json:"nexus_jobs,omitempty"`
		// NexusErrors says what could not be synced.
		NexusErrors string `json:"nexus_errors,omitempty"`
	}
}

// --- projects ---

type projectResponse struct {
	ID            string    `json:"id"`
	Key           string    `json:"key"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	TemplateID    string    `json:"template_id,omitempty"`
	ChannelName   string    `json:"channel_name"`
	VocabularyID  string    `json:"vocabulary_id"`
	RetentionDays *int      `json:"retention_days,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type ProjectOutput struct {
	Body projectResponse
}

type ProjectListOutput struct {
	Body []projectResponse
}

type CreateProjectInput struct {
	ConfigApplyParam
	Body struct {
		Name                 string `json:"name" doc:"Project name" minLength:"1"`
		Key                  string `json:"key,omitempty" doc:"Stable key, unique among projects: lowercase letters, digits, '-' and '_'. Derived from the name if omitted."`
		Description          string `json:"description,omitempty" doc:"Project description"`
		TemplateID           string `json:"template_id,omitempty" doc:"Workflow template ID or key"`
		ChannelName          string `json:"channel_name" doc:"Sharkfin channel name" minLength:"1"`
		VocabularyID         string `json:"vocabulary_id,omitempty" doc:"Vocabulary ID or key (defaults to SDLC)"`
		RetentionDays        *int   `json:"retention_days,omitempty" doc:"Audit log retention in days (nil = permanent)"`
		ChannelAlreadyExists bool   `json:"channel_already_exists,omitempty" doc:"Skip CreateChannel call (use when channel was already created)"`
	}
}

type PatchProjectInput struct {
	ID string `path:"id"`
	ConfigApplyParam
	Body struct {
		Name          string `json:"name,omitempty" doc:"Project name"`
		Key           string `json:"key,omitempty" doc:"New stable key. Omit to keep the current one."`
		Description   string `json:"description,omitempty" doc:"Project description"`
		TemplateID    string `json:"template_id,omitempty" doc:"Workflow template ID or key"`
		ChannelName   string `json:"channel_name,omitempty" doc:"Sharkfin channel name"`
		VocabularyID  string `json:"vocabulary_id,omitempty" doc:"Vocabulary ID or key"`
		RetentionDays *int   `json:"retention_days,omitempty" doc:"Audit log retention in days (nil = permanent)"`
		// ClearRetentionDays when true resets retention_days to NULL (permanent).
		ClearRetentionDays bool `json:"clear_retention_days,omitempty" doc:"Set to true to remove the retention window"`
		ClearDescription   bool `json:"clear_description,omitempty" doc:"Set to true to empty the description"`
		ClearTemplateID    bool `json:"clear_template_id,omitempty" doc:"Set to true to remove the default template"`
	}
}

// --- bots ---

type botResponse struct {
	ID                  string    `json:"id"`
	ProjectID           string    `json:"project_id"`
	APIKeyID            string    `json:"api_key_id"`
	HiveRoleAssignments []string  `json:"hive_role_assignments"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

type BotOutput struct {
	Body botResponse
}

type CreateBotInput struct {
	ID   string `path:"id" doc:"Project ID"`
	Body struct {
		APIKey              string   `json:"api_key,omitempty" doc:"Scoped API key plaintext (BYO-key path only)"`
		APIKeyID            string   `json:"api_key_id,omitempty" doc:"API key ID (BYO-key path only)"`
		HiveRoleAssignments []string `json:"hive_role_assignments,omitempty" doc:"Hive role IDs the bot may claim for"`
		BringYourOwnKey     bool     `json:"bring_your_own_key,omitempty" doc:"Skip auto-generation; supply api_key + optional api_key_id instead"`
	}
}

// BotPlaintextOutput is returned by create-bot and rotate-key — carries
// the bot response plus the one-time plaintext key. The plaintext is
// never returned by any other endpoint.
type BotPlaintextOutput struct {
	Body struct {
		Bot             botResponse `json:"bot"`
		PlaintextAPIKey string      `json:"plaintext_api_key,omitempty"`
	}
}

// --- vocabularies ---

type vocabularyEventResponse struct {
	ID              string   `json:"id"`
	VocabularyID    string   `json:"vocabulary_id"`
	EventType       string   `json:"event_type"`
	MessageTemplate string   `json:"message_template"`
	MetadataKeys    []string `json:"metadata_keys,omitempty"`
}

type vocabularyResponse struct {
	ID           string                    `json:"id"`
	Key          string                    `json:"key"`
	Name         string                    `json:"name"`
	Description  string                    `json:"description,omitempty"`
	ReleaseEvent string                    `json:"release_event,omitempty"`
	Events       []vocabularyEventResponse `json:"events,omitempty"`
	CreatedAt    time.Time                 `json:"created_at"`
	UpdatedAt    time.Time                 `json:"updated_at"`
}

type VocabularyOutput struct {
	Body vocabularyResponse
}

type VocabularyListOutput struct {
	Body []vocabularyResponse
}

type vocabularyEventInput struct {
	EventType       string   `json:"event_type" doc:"Event type, unique within the vocabulary" minLength:"1"`
	MessageTemplate string   `json:"message_template" doc:"Go text/template of the chat message"`
	MetadataKeys    []string `json:"metadata_keys,omitempty" doc:"Metadata keys the template may use"`
}

type CreateVocabularyInput struct {
	ConfigApplyParam
	Body struct {
		Name         string                 `json:"name" doc:"Vocabulary name (unique)" minLength:"1"`
		Key          string                 `json:"key,omitempty" doc:"Stable key, unique among vocabularies: lowercase letters, digits, '-' and '_'. Derived from the name if omitted."`
		Description  string                 `json:"description,omitempty" doc:"Vocabulary description"`
		ReleaseEvent string                 `json:"release_event,omitempty" doc:"Event type that marks a release"`
		Events       []vocabularyEventInput `json:"events,omitempty" doc:"The vocabulary's events"`
	}
}

type PatchVocabularyInput struct {
	ID string `path:"id" doc:"ID or key"`
	ConfigApplyParam
	Body struct {
		Name         *string                 `json:"name,omitempty" doc:"Vocabulary name. Omit to keep it."`
		Key          *string                 `json:"key,omitempty" doc:"New stable key. Omit to keep it."`
		Description  *string                 `json:"description,omitempty" doc:"Description; empty clears it. Omit to keep it."`
		ReleaseEvent *string                 `json:"release_event,omitempty" doc:"Release event; empty clears it. Omit to keep it."`
		Events       *[]vocabularyEventInput `json:"events,omitempty" doc:"Replacement events. Omit to keep them."`
	}
}

// --- audit ---

type auditEventResponse struct {
	ID         string    `json:"id"`
	OccurredAt time.Time `json:"occurred_at"`
	Type       string    `json:"type"`
	AgentID    string    `json:"agent_id"`
	AgentName  string    `json:"agent_name,omitempty"`
	WorkflowID string    `json:"workflow_id,omitempty"`
	Role       string    `json:"role,omitempty"`
	Project    string    `json:"project,omitempty"`
}

type ProjectAuditOutput struct {
	Body struct {
		Events []auditEventResponse `json:"events"`
	}
}

type ProjectInstanceListOutput struct {
	Body []instanceResponse
}

type ProjectWorkItemListOutput struct {
	Body []workItemResponse
}

// --- approvals ---

// ApprovalListOutput is a JSON array of flowv1.WorkItemApproval as ProtoJSON.
type ApprovalListOutput struct {
	ContentType string `header:"Content-Type"`
	Body        []byte
}

// --- gate cards ---

type gateCardOptionBody struct {
	ID           string `json:"id,omitempty" doc:"Option ID on the card; defaults to its letter (A, B, ...)"`
	Label        string `json:"label" doc:"Option label"`
	Action       string `json:"action" enum:"approve,reject" doc:"What choosing the option does"`
	TransitionID string `json:"transition_id,omitempty" doc:"Approval transition (ID or key) out of the gate step; approve options only"`
	AttachmentID string `json:"attachment_id,omitempty" doc:"Shown with the option: an attachment of this work item, latest_video for its newest video, or a Sharkfin attachment with the same check as attachment_ids; Flow uploads a copy it owns"`
}

type CreateGateCardInput struct {
	ID   string `path:"id" doc:"Work item ID"`
	Body struct {
		Channel           string               `json:"channel,omitempty" doc:"Channel to post in; defaults to the instance's notify channel"`
		Question          string               `json:"question,omitempty" doc:"Question text; defaults to one naming the item and its step"`
		Options           []gateCardOptionBody `json:"options,omitempty" doc:"Options (at most 10); default Approve and Send back, or with allow_other a single Approve. Approving may come with a note, rejecting needs one"`
		AllowOther        *bool                `json:"allow_other,omitempty" doc:"Allow a free-text answer besides the options, applied as other_action with the text as comment"`
		OtherAction       string               `json:"other_action,omitempty" doc:"What a free-text answer does: reject or empty (ignored). Notes never approve."`
		For               []string             `json:"for,omitempty" doc:"Only these handles' answers count"`
		ReplyTo           []string             `json:"reply_to,omitempty" doc:"Chat handles that the answers mention (at most 10); defaults to the caller, or the instance's Lead if the caller has no handle"`
		AttachmentIDs     []string             `json:"attachment_ids,omitempty" doc:"Sharkfin attachments shown with the question, which the signed-in person must be able to read in Sharkfin (403 otherwise, also for API keys and client certificates); Flow uploads copies it owns. The first video of attachment_ids, then item_attachment_ids, or else the first picture, is shown inside the card"`
		ItemAttachmentIDs []string             `json:"item_attachment_ids,omitempty" doc:"Attachments of this work item shown with the question, or latest_video for its newest video; at most 10 together with attachment_ids"`
	}
}

type gateCardResponse struct {
	ID                     string                  `json:"id"`
	WorkItemID             string                  `json:"work_item_id"`
	InstanceID             string                  `json:"instance_id"`
	StepID                 string                  `json:"step_id"`
	Channel                string                  `json:"channel"`
	QuestionMessageID      int64                   `json:"question_message_id"`
	QuestionSeq            int64                   `json:"question_seq"`
	Question               string                  `json:"question"`
	Options                []domain.GateCardOption `json:"options"`
	AllowOther             bool                    `json:"allow_other"`
	OtherAction            string                  `json:"other_action,omitempty"`
	AllowedResponders      []string                `json:"allowed_responders,omitempty"`
	Status                 string                  `json:"status"`
	ResolvedReplyMessageID int64                   `json:"resolved_reply_message_id,omitempty"`
	ResolvedBy             string                  `json:"resolved_by,omitempty"`
	ResolvedAt             *time.Time              `json:"resolved_at,omitempty"`
	CreatedAt              time.Time               `json:"created_at"`
}

func gateCardToResponse(c *domain.GateCard) gateCardResponse {
	return gateCardResponse{
		ID: c.ID, WorkItemID: c.WorkItemID, InstanceID: c.InstanceID, StepID: c.StepID, Channel: c.Channel,
		QuestionMessageID: c.QuestionMessageID, QuestionSeq: c.QuestionSeq, Question: c.Question, Options: c.Options,
		AllowOther: c.AllowOther, OtherAction: c.OtherAction, AllowedResponders: c.AllowedResponders, Status: c.Status,
		ResolvedReplyMessageID: c.ResolvedReplyMessageID, ResolvedBy: c.ResolvedBy, ResolvedAt: c.ResolvedAt, CreatedAt: c.CreatedAt,
	}
}

type GateCardOutput struct {
	Body gateCardResponse
}

type GateCardListOutput struct {
	Body []gateCardResponse
}

// --- agents ---

type AgentFilterInput struct {
	TeamID     string `query:"team_id"`
	Assigned   string `query:"assigned" enum:"true,false"`
	WorkflowID string `query:"workflow_id"`
	Role       string `query:"role"`
	Project    string `query:"project"`
}

// agentResponse uses *time.Time for LeaseExpiresAt because
// encoding/json does not honour omitempty on a zero time.Time.
// Idle agents serialise LeaseExpiresAt as omitted; active agents
// serialise it as an RFC3339 string.
type agentResponse struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	TeamID            string     `json:"team_id,omitempty"`
	Model             string     `json:"model,omitempty"`
	Runtime           string     `json:"runtime,omitempty"`
	CurrentRole       string     `json:"current_role,omitempty"`
	CurrentProject    string     `json:"current_project,omitempty"`
	CurrentWorkflowID string     `json:"current_workflow_id,omitempty"`
	LeaseExpiresAt    *time.Time `json:"lease_expires_at,omitempty"`
}

type AgentListOutput struct {
	Body struct {
		Agents []agentResponse `json:"agents"`
	}
}
