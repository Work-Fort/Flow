// SPDX-License-Identifier: Apache-2.0

// Package domain defines core types and port interfaces for Flow.
// This package has no infrastructure dependencies.
package domain

import (
	"encoding/json"
	"time"
)

type StepType string
type ApprovalMode string
type ApprovalDecision string
type InstanceStatus string
type Priority string

const (
	StepTypeTask StepType = "task"
	StepTypeGate StepType = "gate"

	ApprovalModeAny       ApprovalMode = "any"
	ApprovalModeUnanimous ApprovalMode = "unanimous"

	ApprovalDecisionApproved ApprovalDecision = "approved"
	ApprovalDecisionRejected ApprovalDecision = "rejected"

	InstanceStatusActive    InstanceStatus = "active"
	InstanceStatusPaused    InstanceStatus = "paused"
	InstanceStatusCompleted InstanceStatus = "completed"
	InstanceStatusArchived  InstanceStatus = "archived"

	PriorityCritical Priority = "critical"
	PriorityHigh     Priority = "high"
	PriorityNormal   Priority = "normal"
	PriorityLow      Priority = "low"
)

type WorkflowTemplate struct {
	ID string `json:"id"`
	// Key is the template's stable identity in config files: unique
	// among templates. Flow derives one from Name when none is given.
	Key              string            `json:"key"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	Version          int               `json:"version"`
	Steps            []Step            `json:"steps"`
	Transitions      []Transition      `json:"transitions"`
	RoleMappings     []RoleMapping     `json:"role_mappings"`
	IntegrationHooks []IntegrationHook `json:"integration_hooks"`
	// UIConfig is an opaque, client-owned JSON object (or nil). Flow
	// stores and returns it verbatim and never interprets its contents.
	UIConfig json.RawMessage `json:"ui_config,omitempty"`
	// Protected lets only policy:operate change the template.
	Protected bool `json:"protected,omitempty"`
	// SetProtected changes Protected on UpdateTemplate, which ignores that
	// field itself, so that a writer holding a stale template cannot clear the
	// mark. It is never stored or returned.
	SetProtected *bool `json:"-"`
	// Imported: the template came from a catalog, so its texts are never rendered
	// with text/template. Only GetTemplate sets it.
	Imported  bool      `json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Step struct {
	ID         string          `json:"id"`
	TemplateID string          `json:"template_id"`
	Key        string          `json:"key"`
	Name       string          `json:"name"`
	Type       StepType        `json:"type"`
	Position   int             `json:"position"`
	Approval   *ApprovalConfig `json:"approval,omitempty"`
	// TimedWake, when set, arms a one-shot wake of the item at the time a
	// field of the item names, while the item is at this step.
	TimedWake *StepTimedWake `json:"timed_wake,omitempty"`
}

type ApprovalConfig struct {
	Mode              ApprovalMode `json:"mode"`
	RequiredApprovers int          `json:"required_approvers"`
	ApproverRoleID    string       `json:"approver_role_id"`
	RejectionStepID   string       `json:"rejection_step_id,omitempty"`
	NoSelfApproval    bool         `json:"no_self_approval,omitempty"`
	// Subject, when set, makes approvals be for one exact action that Flow
	// saves when an item enters the gate.
	Subject *GateSubjectConfig `json:"subject,omitempty"`
	// RequireSignature refuses approvals and rejections without an
	// ApprovalSignature. Flow only checks that there is one.
	RequireSignature bool `json:"require_signature,omitempty"`
	// AllowNonApproverClose lets callers without ApproverRoleID take a
	// close_without_publishing transition from the gate to a terminal step.
	AllowNonApproverClose bool `json:"allow_non_approver_close,omitempty"`
	// HumanOnly takes decisions only from verified people. No capability, admin
	// rights included, stands in for that.
	HumanOnly bool `json:"human_only,omitempty" yaml:"human_only,omitempty"`
	// AllowedApprovers, when not empty, are the only principals or usernames
	// whose decisions count, ignoring case.
	AllowedApprovers []string `json:"allowed_approvers,omitempty" yaml:"allowed_approvers,omitempty"`
}

// Pinned reports whether the gate says who has to approve: an item that waits
// for one at such a gate waits for its approval, not only for its end.
func (a *ApprovalConfig) Pinned() bool {
	return a != nil && (a.HumanOnly || len(a.AllowedApprovers) > 0 || a.ApproverRoleID != "" || a.RequiredApprovers > 1)
}

type Transition struct {
	ID             string `json:"id"`
	TemplateID     string `json:"template_id"`
	Key            string `json:"key"`
	Name           string `json:"name"`
	FromStepID     string `json:"from_step_id"`
	ToStepID       string `json:"to_step_id"`
	Guard          string `json:"guard,omitempty"`
	RequiredRoleID string `json:"required_role_id,omitempty"`
}

type RoleMapping struct {
	ID             string   `json:"id"`
	TemplateID     string   `json:"template_id"`
	StepID         string   `json:"step_id"`
	RoleID         string   `json:"role_id"`
	AllowedActions []string `json:"allowed_actions"`
}

type IntegrationHook struct {
	ID           string          `json:"id"`
	TemplateID   string          `json:"template_id"`
	TransitionID string          `json:"transition_id"`
	Event        string          `json:"event"`
	AdapterType  string          `json:"adapter_type"`
	Action       string          `json:"action"`
	Config       json.RawMessage `json:"config,omitempty"`
	// Imported: see WorkflowTemplate.Imported.
	Imported bool `json:"-"`
}

type WorkflowInstance struct {
	ID string `json:"id"`
	// Key is the instance's stable identity in config files: unique
	// among instances. Flow derives one from Name when none is given.
	Key             string `json:"key"`
	TemplateID      string `json:"template_id"`
	TemplateVersion int    `json:"template_version"`
	TeamID          string `json:"team_id"`
	// Lead is the Hive agent ID of the agent that answers for the instance's
	// gates and reviews; Flow wakes it when an item enters one. Empty: nobody.
	Lead               string              `json:"lead,omitempty"`
	ProjectID          string              `json:"project_id,omitempty"`
	Name               string              `json:"name"`
	Status             InstanceStatus      `json:"status"`
	IntegrationConfigs []IntegrationConfig `json:"integration_configs,omitempty"`
	// UIConfig is an opaque, client-owned JSON object (or nil). Flow
	// stores and returns it verbatim and never interprets its contents.
	UIConfig json.RawMessage `json:"ui_config,omitempty"`
	// Rules are the instance's rules (see Rule). The release_hook
	// integration config is not among them: Flow converts it into a preset
	// rule when it runs the rules. On UpdateInstance, nil leaves the rules
	// unchanged and an empty list removes them.
	Rules []InstanceRule `json:"rules,omitempty"`
	// AcceptsItemsFrom lists the keys of the instances whose rules may
	// create items in this one. On UpdateInstance, nil leaves it unchanged.
	AcceptsItemsFrom []string `json:"accepts_items_from,omitempty"`
	// MaxWIP is how many items may be active (past the template's first step
	// and not at a final one) at once; 0 is no limit. An item that would
	// exceed it can't leave the first step (ErrMaxWIP).
	MaxWIP int `json:"max_wip,omitempty"`
	// Protected lets only policy:operate change the instance. Its items
	// move as usual.
	Protected bool `json:"protected,omitempty"`
	// SetProtected changes Protected on UpdateInstance (see
	// WorkflowTemplate.SetProtected).
	SetProtected *bool `json:"-"`
	// Move changes TeamID and ProjectID on UpdateInstance, which ignores
	// those two fields themselves, so that a writer holding a stale instance
	// cannot revert a move. It is never stored or returned.
	Move      *InstanceMove `json:"-"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// AcceptsItemsFromInstance reports whether rules of the instance src may create
// items in i: always for i itself, otherwise when i lists src's key.
func (i *WorkflowInstance) AcceptsItemsFromInstance(src *WorkflowInstance) bool {
	if src == nil {
		return false
	}
	if src.ID == i.ID {
		return true
	}
	for _, k := range i.AcceptsItemsFrom {
		if k != "" && (k == src.Key || k == src.ID) {
			return true
		}
	}
	return false
}

type IntegrationConfig struct {
	ID          string          `json:"id"`
	InstanceID  string          `json:"instance_id"`
	AdapterType string          `json:"adapter_type"`
	Config      json.RawMessage `json:"config"`
}

type WorkItem struct {
	ID              string          `json:"id"`
	InstanceID      string          `json:"instance_id"`
	Title           string          `json:"title"`
	Description     string          `json:"description"`
	CurrentStepID   string          `json:"current_step_id"`
	AssignedAgentID string          `json:"assigned_agent_id,omitempty"`
	Priority        Priority        `json:"priority"`
	Fields          json.RawMessage `json:"fields,omitempty"`
	// ApprovedCommit is the only pull request head Flow may merge. Only
	// WorkItemPatch.ApprovedCommit writes it.
	ApprovedCommit string `json:"approved_commit,omitempty"`
	// Tags are sorted, lowercase and unique (see NormalizeTags).
	Tags          []string       `json:"tags,omitempty"`
	ExternalLinks []ExternalLink `json:"external_links,omitempty"`
	// MilestoneID is the milestone the item is planned in; empty when
	// unassigned. An icebox item never has one.
	MilestoneID string `json:"milestone_id,omitempty"`
	// Bucket is backlog or icebox.
	Bucket Bucket `json:"bucket"`
	// Rank orders items within their (milestone, bucket) group, ascending.
	Rank int64 `json:"rank"`
	// Horizon is the band of the default stack the item is in; only stacked
	// listings set it.
	Horizon   WorkItemHorizon `json:"horizon,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// SentBackCommit is the tip a work item's Combine branch had when the item was
// sent back for rework. The next hand-in must bring another commit.
type SentBackCommit struct {
	WorkItemID string
	Repo       string
	Branch     string
	Commit     string
}

// PRMerger records which authenticated principal had Flow merge a work item's
// pull request. It is saved before the merge, because the forge's merge event
// may arrive before the merge call returns, and lives outside
// work_items.fields because clients can write those.
type PRMerger struct {
	WorkItemID string
	Number     int64
	// Head is the merged head commit.
	Head string
	// Kind and Principal are as in Approval.ApproverKind and ApproverPrincipal.
	Kind      string
	Principal string
}

// PRRework records that a work item was sent back for rework with its pull
// request open. It lives outside work_items.fields because clients can write
// those: a worker must not be able to set the head, or clear the record to skip
// the checks.
type PRRework struct {
	WorkItemID string
	// Head is the head of the pull request branch that Flow knows, and the only
	// one a new publish may replace.
	Head string
	// Reason is why the item was sent back.
	Reason string
}

type ExternalLink struct {
	ID          string `json:"id"`
	WorkItemID  string `json:"work_item_id"`
	ServiceType string `json:"service_type"`
	Adapter     string `json:"adapter"`
	ExternalID  string `json:"external_id"`
	URL         string `json:"url,omitempty"`
	// RequiredApproval marks a blocking link that only the approval of the
	// blocking item satisfies, not its end or its removal.
	RequiredApproval bool `json:"required_approval,omitempty"`
}

type TransitionHistory struct {
	ID           string `json:"id"`
	WorkItemID   string `json:"work_item_id"`
	FromStepID   string `json:"from_step_id"`
	ToStepID     string `json:"to_step_id"`
	TransitionID string `json:"transition_id"`
	// TriggeredBy is who made the transition: the authenticated caller, or an
	// internal actor such as "system:nexus".
	TriggeredBy string `json:"triggered_by"`
	// OnBehalfOf is another name the client gave for the actor, unverified.
	OnBehalfOf string `json:"on_behalf_of,omitempty"`
	Reason     string `json:"reason,omitempty"`
	// Report is the Markdown report the client sent with the transition (a
	// worker's hand-in report), redacted of known secret shapes.
	Report    string    `json:"report,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	// PrincipalKind and Principal say which authenticated principal caused the
	// transition, as Approval.ApproverKind and ApproverPrincipal do: the
	// caller, or, when Flow only follows a pull request's merge, who merged it
	// through Flow. Empty for internal actors (rules, schedules, Nexus) and
	// pull requests merged elsewhere. Only the server sets them.
	PrincipalKind string `json:"principal_kind,omitempty"`
	Principal     string `json:"principal,omitempty"`
}

type Approval struct {
	ID         string `json:"id"`
	WorkItemID string `json:"work_item_id"`
	StepID     string `json:"step_id"`
	// AgentID is who decided: the authenticated caller.
	AgentID string `json:"agent_id"`
	// OnBehalfOf is another name the client gave for the approver, unverified.
	OnBehalfOf string           `json:"on_behalf_of,omitempty"`
	Decision   ApprovalDecision `json:"decision"`
	Comment    string           `json:"comment,omitempty"`
	Timestamp  time.Time        `json:"timestamp"`
	// ApproverKind and ApproverPrincipal say who the authenticated caller was:
	// "user" with the OIDC subject, "agent" with the principal ID, "service",
	// or "external" for a sign-in of an additional issuer. Empty when unknown.
	ApproverKind      string `json:"approver_kind,omitempty"`
	ApproverPrincipal string `json:"approver_principal,omitempty"`
	// SubjectID and SubjectDigest name the GateSubject decided on, if the
	// gate has one.
	SubjectID     string `json:"subject_id,omitempty"`
	SubjectDigest string `json:"subject_digest,omitempty"`
	// Signature is what the approver's device signed, if it was sent.
	Signature *ApprovalSignature `json:"signature,omitempty"`
}

// IdentityAgent is Flow's view of a Hive agent — the fields Flow needs.
type IdentityAgent struct {
	ID     string
	Name   string
	TeamID string
	Roles  []IdentityRole
}

// IdentityRole is Flow's view of a Hive role.
type IdentityRole struct {
	ID       string
	Name     string
	ParentID string
}

// --- runtime driver value types ---

// VolumeRef identifies a volume/drive the runtime can attach to an agent
// runtime. It is deliberately opaque: the orchestrator passes whatever
// the driver returned from CloneWorkItemVolume or GetProjectMasterRef
// back into StartAgentRuntime. Drivers interpret the Ref themselves.
//
// Maps cleanly to k8s: Kind="k8s-pvc", ID=<PVC name in the agent
// namespace>. Maps to Nexus: Kind="nexus-drive", ID=<drive UUID>.
type VolumeRef struct {
	// Kind is driver-specific ("nexus-drive", "k8s-pvc", "stub", …).
	Kind string `json:"kind"`
	// ID is driver-specific (drive ID, PVC name, …).
	ID string `json:"id"`
	// Node optionally identifies the runtime daemon owning this volume
	// (used for multi-daemon Nexus placement affinity).
	Node string `json:"node,omitempty"`
}

// --- audit events ---

type AuditEventType string

const (
	AuditEventAgentClaimed               AuditEventType = "agent_claimed"
	AuditEventAgentReleased              AuditEventType = "agent_released"
	AuditEventLeaseRenewed               AuditEventType = "lease_renewed"
	AuditEventLeaseExpiredBySweeper      AuditEventType = "lease_expired_by_sweeper"
	AuditEventCombinePushReceived        AuditEventType = "combine_push_received"
	AuditEventCombineMergeReceived       AuditEventType = "combine_merge_received"
	AuditEventProjectChannelCreateFailed AuditEventType = "project_channel_create_failed"

	// Setting up projects. The payload names the run, the person and the caller.
	AuditEventProvisioningStarted   AuditEventType = "provisioning_started"
	AuditEventProvisioningRetried   AuditEventType = "provisioning_step_retried"
	AuditEventProvisioningConfirmed AuditEventType = "provisioning_step_confirmed"
	AuditEventProvisioningCancelled AuditEventType = "provisioning_cancelled"
	AuditEventForgeBranchPublished  AuditEventType = "forge_branch_published"
	AuditEventForgePROpened         AuditEventType = "forge_pr_opened"
	AuditEventForgePRMerged         AuditEventType = "forge_pr_merged"
	AuditEventForgePRUpdated        AuditEventType = "forge_pr_updated"
	AuditEventForgePRClosed         AuditEventType = "forge_pr_closed"
	AuditEventForgePRAdopted        AuditEventType = "forge_pr_adopted"
	AuditEventForgeCommitApproved   AuditEventType = "forge_commit_approved"
	AuditEventForgeUnapprovedMerge  AuditEventType = "forge_unapproved_merge"
	AuditEventForgeHookFailed       AuditEventType = "forge_hook_failed"
	AuditEventTemplateImported      AuditEventType = "template_imported"
	AuditEventTemplateAdvisory      AuditEventType = "template_advisory"
	AuditEventReleasePromoted       AuditEventType = "release_promoted"
	AuditEventGitHubWebhookReceived AuditEventType = "github_webhook_received"
	AuditEventGitHubPRSynced        AuditEventType = "github_pr_synced"
	AuditEventAccessRequestApproved AuditEventType = "access_request_approved"
	AuditEventAccessRequestRejected AuditEventType = "access_request_rejected"
	AuditEventWorkerSpawned         AuditEventType = "worker_spawned"
	// AuditEventWorkItemAutoStarted records an automatic start of a ready
	// item (runtime config auto_start), or a start that was refused or failed.
	AuditEventWorkItemAutoStarted AuditEventType = "work_item_auto_started"
	AuditEventWorkerSpawnFailed   AuditEventType = "worker_spawn_failed"
	// AuditEventWorkerSkippedForPerson records that an item got no worker
	// because a person is assigned to it. It is recorded once, not per check.
	AuditEventWorkerSkippedForPerson AuditEventType = "worker_skipped_for_person"
	// AuditEventWorkerSkippedForApproval records that an item got no worker
	// because an item it depends on is not approved.
	AuditEventWorkerSkippedForApproval AuditEventType = "worker_skipped_for_approval"
	// AuditEventWorkerSpawnQueued records a worker start that waits for a
	// free VM slot. It is recorded once, not per attempt.
	AuditEventWorkerSpawnQueued    AuditEventType = "worker_spawn_queued"
	AuditEventWorkerTornDown       AuditEventType = "worker_torn_down"
	AuditEventWorkerTeardownFailed AuditEventType = "worker_teardown_failed"
	// AuditEventWorkerTeardownWedged means Flow gave up: an operator has to
	// remove the worker's resources.
	AuditEventWorkerTeardownWedged AuditEventType = "worker_teardown_wedged"
	// AuditEventWorkerExited records a worker found stopped while its work
	// item still needed it, with a snapshot of its last log lines.
	AuditEventWorkerExited AuditEventType = "worker_exited"
	// AuditEventWorkerReaped records a worker that disappeared (reaped by the
	// runtime or removed externally) while its work item still needed it.
	AuditEventWorkerReaped AuditEventType = "worker_reaped"
	// AuditEventWorkerPreempted records, instead of the two above, a worker whose
	// host was reclaimed or drained and that Flow starts again by itself. The
	// payload says what is known about its unpushed work.
	AuditEventWorkerPreempted AuditEventType = "worker_preempted"
	// AuditEventWorkerRestarted and AuditEventWorkerStopped record operator
	// actions; a stop suppresses silent-death notices until the next spawn.
	AuditEventWorkerRestarted AuditEventType = "worker_restarted"
	AuditEventWorkerStopped   AuditEventType = "worker_stopped"
	// AuditEventWorkerWorkSave records, after an operator's stop or restart,
	// whether the worker pushed to its WipBranch while it was stopping. It is
	// not one of WorkerLifecycleEvents: it changes nothing about the worker.
	AuditEventWorkerWorkSave AuditEventType = "worker_work_save"
	// AuditEventWorkerToolVMCreated and AuditEventWorkerToolVMRemoved record the VM
	// in which a worker attempt's tools run. They never hold its exec token.
	AuditEventWorkerToolVMCreated AuditEventType = "worker_tool_vm_created"
	AuditEventWorkerToolVMRemoved AuditEventType = "worker_tool_vm_removed"
	// AuditEventWorkerPauseHeld and AuditEventWorkerPauseReleased record that a pause
	// in Hive holds a worker's VMs, and that it ended.
	AuditEventWorkerPauseHeld     AuditEventType = "worker_pause_held"
	AuditEventWorkerPauseReleased AuditEventType = "worker_pause_released"
	// AuditEventRemoteDeviceAttached and AuditEventRemoteDeviceReleased record
	// the remote devices Nexus leased to a worker VM or job, and their release
	// when it stopped.
	AuditEventRemoteDeviceAttached AuditEventType = "remote_device_attached"
	AuditEventRemoteDeviceReleased AuditEventType = "remote_device_released"
	// AuditEventWorkCheckOverridden records a transition committed without
	// its require_commits check, with the reason given.
	AuditEventWorkCheckOverridden AuditEventType = "work_check_overridden"
	// AuditEventForgeChecksOverridden records a merge made although checks had
	// not passed or could not be read, with the reason given.
	AuditEventForgeChecksOverridden AuditEventType = "forge_checks_overridden"
	// AuditEventGitHubEventHandled records one event of Combine's upstream
	// feed and what Flow did with it.
	AuditEventGitHubEventHandled AuditEventType = "github_event_handled"
	// AuditEventReleaseHookQueued and AuditEventReleaseHookFailed record the
	// outcome of an instance's release hook for one release.
	AuditEventReleaseHookQueued AuditEventType = "release_hook_queued"
	AuditEventReleaseHookFailed AuditEventType = "release_hook_failed"
	// AuditEventRuleRunSucceeded and AuditEventRuleRunFailed record the
	// outcome of one run of an instance rule (see domain.InstanceRule).
	AuditEventRuleRunSucceeded AuditEventType = "rule_run_succeeded"
	AuditEventRuleRunFailed    AuditEventType = "rule_run_failed"
	// AuditEventRuleRunRetried records who started a run again by hand.
	AuditEventRuleRunRetried AuditEventType = "rule_run_retried"
	// AuditEventRuleSkipped records a rule that did not run for an event
	// because the chain of rules got too deep.
	AuditEventRuleSkipped AuditEventType = "rule_skipped"
	// AuditEventGitHubEventsLost means events expired from the feed before
	// Flow read them.
	AuditEventGitHubEventsLost AuditEventType = "github_events_lost"
	// AuditEventGitHubFeedReset means the feed restarted below Flow's cursor
	// and is read again from the beginning.
	AuditEventGitHubFeedReset AuditEventType = "github_feed_reset"
	// AuditEventChatMentionUnresolved means a notice was delivered but the
	// listed handles are unknown to the chat service, so nobody was woken.
	AuditEventChatMentionUnresolved AuditEventType = "chat_mention_unresolved"
	// AuditEventHandInNoticeFailed means an item was handed in for review but
	// the chat notice about it could not be delivered.
	AuditEventHandInNoticeFailed AuditEventType = "hand_in_notice_failed"
	AuditEventPolicyUpdated      AuditEventType = "policy_updated"
	AuditEventPolicyImported     AuditEventType = "policy_imported"
	AuditEventPolicyRolledBack   AuditEventType = "policy_rolled_back"
	// Agent provider changes name the provider, its kind and the actor only.
	AuditEventAgentProviderAdded          AuditEventType = "agent_provider_added"
	AuditEventAgentProviderUpdated        AuditEventType = "agent_provider_updated"
	AuditEventAgentProviderRemoved        AuditEventType = "agent_provider_removed"
	AuditEventAgentProviderDefaultChanged AuditEventType = "agent_provider_default_changed"
	// AuditEventAgentProviderKeyRejected means a worker found out that the
	// provider refuses its API key.
	AuditEventAgentProviderKeyRejected AuditEventType = "agent_provider_key_rejected"
	// AuditEventAgentProviderSignedIn means someone reported that they signed
	// a sign-in provider in, which starts a new generation.
	AuditEventAgentProviderSignedIn AuditEventType = "agent_provider_signed_in"
	// AuditEventAgentProviderSignInRequired means a worker of a sign-in
	// provider found its sign-in rejected or missing (exit code 77). It names
	// the work item and the generation, which allows one requeue per item and
	// sign-in.
	AuditEventAgentProviderSignInRequired AuditEventType = "agent_provider_sign_in_required"
	// AuditEventAgentProviderTested names the provider, its kind, the model, the
	// actor and the result.
	AuditEventAgentProviderTested AuditEventType = "agent_provider_tested"
	// AuditEventAgentNetworkUpdated names the changed network settings and the
	// actor, never the values.
	AuditEventAgentNetworkUpdated AuditEventType = "agent_network_updated"
	// Milestone events name the milestone, its scope and the actor.
	// AuditEventWorkItemUpdated records an edit of a work item: the names of what
	// changed, and the tags added and removed.
	AuditEventWorkItemUpdated AuditEventType = "work_item_updated"

	AuditEventMilestoneCreated   AuditEventType = "milestone_created"
	AuditEventMilestoneActivated AuditEventType = "milestone_activated"
	AuditEventMilestoneCompleted AuditEventType = "milestone_completed"
	AuditEventMilestoneReordered AuditEventType = "milestone_reordered"
	AuditEventMilestoneDeleted   AuditEventType = "milestone_deleted"
	// Link events name the parent milestone and the child milestone.
	AuditEventMilestoneLinked   AuditEventType = "milestone_linked"
	AuditEventMilestoneUnlinked AuditEventType = "milestone_unlinked"

	// AuditEventGateCardPosted: Flow posted a gate card; superseded
	// cards are named in the payload.
	AuditEventGateCardPosted AuditEventType = "gate_card_posted"
	// AuditEventGateCardResolved: an answer to a gate card approved or
	// rejected its item, attributed to the responder.
	AuditEventGateCardResolved AuditEventType = "gate_card_resolved"
	// AuditEventGateCardDenied: an answer to a gate card was refused (the
	// responder may not answer, or the approval or rejection was denied).
	AuditEventGateCardDenied AuditEventType = "gate_card_denied"
	// AuditEventGateCardWithdrawn: Flow took an open gate card back, because
	// its item changed after the card was posted.
	AuditEventGateCardWithdrawn AuditEventType = "gate_card_withdrawn"

	// AuditEventWorkerTraceRead: someone read a worker trace. The payload
	// names the item, attempt and reader, never any event content.
	AuditEventWorkerTraceRead AuditEventType = "worker_trace_read"

	// Hold events name the hold, its target, generation, state, actor and
	// delegate, never a prompt or a secret.
	AuditEventHoldCreated  AuditEventType = "hold_created"
	AuditEventHoldReleased AuditEventType = "hold_released"
	AuditEventHoldUpdated  AuditEventType = "hold_updated"

	// AuditEventInstanceMoved names the old and the new team and project of an
	// instance and the actor.
	AuditEventInstanceMoved AuditEventType = "instance_moved"

	// AuditEventRuntimeSettingsUpdated names the actor, the new revision and the
	// old and new value of each changed runtime setting.
	AuditEventRuntimeSettingsUpdated AuditEventType = "runtime_settings_updated"
	// AuditEventNexusOriginsUpdated names the actor, the new revision and the
	// approvals of Nexus servers before and after.
	AuditEventNexusOriginsUpdated AuditEventType = "nexus_origins_updated"
)

// WorkerLifecycleEvents lists the audit events that make up a worker's
// history.
var WorkerLifecycleEvents = []AuditEventType{
	AuditEventWorkerSpawned, AuditEventWorkerSpawnFailed, AuditEventWorkerSpawnQueued, AuditEventWorkerTornDown,
	AuditEventWorkerExited, AuditEventWorkerReaped, AuditEventWorkerPreempted, AuditEventWorkerRestarted, AuditEventWorkerStopped,
}

// AuditEvent is a single durable record of an agent-pool lifecycle
// transition. Flow is the legal audit primary; Sharkfin transcripts are
// a human-readable derivation.
//
// AuditEventLeaseExpiredBySweeper is reserved for a future plan that
// wires either a Hive-sweeper webhook into Flow or a Flow-startup
// reconciliation pass. No Step 1 code path produces this type.
type AuditEvent struct {
	ID             string
	OccurredAt     time.Time
	Type           AuditEventType
	AgentID        string
	AgentName      string
	WorkflowID     string
	Role           string
	Project        string
	LeaseExpiresAt time.Time       // zero-valued when not applicable.
	Payload        json.RawMessage // free-form context; may be nil.
}

// RuntimeHandle identifies a running agent runtime instance. The
// orchestrator retains the handle between StartAgentRuntime and
// StopAgentRuntime; drivers interpret it themselves.
//
// Maps to k8s: Kind="k8s-pod", ID=<pod name in the agent namespace>.
// Maps to Nexus: Kind="nexus-vm", ID=<VM ID>.
type RuntimeHandle struct {
	// Kind is driver-specific ("nexus-vm", "k8s-pod", "stub", …).
	Kind string `json:"kind"`
	// ID is driver-specific (VM ID, pod name, …).
	ID string `json:"id"`
	// Node optionally identifies the runtime daemon owning this VM.
	Node string `json:"node,omitempty"`
}

// WorkerTeardown is a worker that still has to be removed. The record exists
// from the moment a work item leaves its worker steps until the teardown
// succeeds. VM and drive names derive from the work item ID.
type WorkerTeardown struct {
	WorkItemID string
	InstanceID string
	NodeURL    string
	// Token identifies this request, so finishing an older teardown never
	// removes the record of a newer one.
	Token       string
	Attempts    int
	LastError   string
	NextRetryAt time.Time
	// Wedged records are no longer retried by the reconciler.
	Wedged bool
	// KeepWorkspace leaves the item's workspace for its next worker.
	KeepWorkspace bool
	// SaveWork gives the worker the long grace of an operator's stop, to push
	// its unpushed work.
	SaveWork bool
}

// WorkerLog is the end of the log of a worker that ended normally.
type WorkerLog struct {
	WorkItemID string
	// SpawnEventID is the worker_spawned event of the worker.
	SpawnEventID string
	Tail         string
	// Error says why Tail is empty.
	Error   string
	SavedAt time.Time
}

// SpawnWait is what a queued worker start waits for.
type SpawnWait string

const (
	SpawnWaitSlot        SpawnWait = ""             // a free VM slot
	SpawnWaitProvider    SpawnWait = "provider"     // an agent provider that does not exist yet
	SpawnWaitProviderKey SpawnWait = "provider_key" // a new key for a provider that rejected its own
	SpawnWaitSignIn      SpawnWait = "sign_in"      // a sign-in for a sign-in provider that has none
	// SpawnWaitStart marks a start that is running or was running when Flow
	// stopped. It waits for nothing: the record only makes the start survive
	// a restart, after which the reconciler runs it again.
	SpawnWaitStart SpawnWait = "starting"
	// SpawnWaitBudget waits until a routing candidate has quota again
	// (NextRetryAt is when Allot expects it).
	SpawnWaitBudget SpawnWait = "budget"
	// SpawnWaitDevice waits until a remote device that is leased to someone
	// else is free (Nexus answered 409).
	SpawnWaitDevice SpawnWait = "device"
	// SpawnWaitAccount waits for a sign-in of the routed accounts the item
	// could use. In local mode Flow sees a sign-in by itself. On the cluster it
	// cannot, so there the start goes on when someone restarts the worker or
	// Hive offers another account.
	SpawnWaitAccount SpawnWait = "account"
	// SpawnWaitImage waits until Hive has an image for the worker's runtime and
	// tool set.
	SpawnWaitImage SpawnWait = "image"
	// SpawnWaitHold waits until the worker's open hold is released: while a
	// target is held, Flow starts nothing for it.
	SpawnWaitHold SpawnWait = "hold"
	// SpawnWaitRuntime waits until the worker runtime (Nexus) can be reached
	// again. Flow gives up after a while.
	SpawnWaitRuntime SpawnWait = "runtime"
)

// ForProvider reports whether w is a wait for a usable agent provider.
func (w SpawnWait) ForProvider() bool {
	return w == SpawnWaitProvider || w == SpawnWaitProviderKey || w == SpawnWaitSignIn
}

// QueuedSpawn is a worker start waiting for a free VM slot on a runtime node,
// or for an agent provider, or a start in progress (SpawnWaitStart).
// The record exists until the worker starts, fails permanently, or is no
// longer wanted.
type QueuedSpawn struct {
	WorkItemID string
	InstanceID string
	WaitingFor SpawnWait
	// Nodes are the runtime nodes whose VM limit the item waits on; empty
	// while that is unknown.
	Nodes []string
	// Token identifies this request; see WorkerTeardown.Token.
	Token string
	// RunID is the ID that the run of the worker gets (WorkerRun.ID). It stays
	// the same however often the start is tried, also after a restart of Flow;
	// every newly requested start has another one. Empty only in records of
	// older versions.
	RunID       string
	QueuedAt    time.Time
	Attempts    int
	LastError   string
	NextRetryAt time.Time
	// Notified is set once the waiting notice has been handled.
	Notified bool
	// KeepWorkspace makes the worker continue in the item's old workspace.
	KeepWorkspace bool
	// ExcludedCandidates are routing candidate IDs that ran out of quota for
	// the item; they are skipped until a budget wait expires, or until they have
	// quota again when an image wait is rechecked.
	ExcludedCandidates []string
	// ReadmittedCandidates is WorkerSpec.ReadmittedCandidates.
	ReadmittedCandidates int
	// SignInShares are the accounts that need a sign-in. Unlike
	// ExcludedCandidates they outlast a budget wait.
	SignInShares SignInShares
}

// PolicyRevision is one immutable version of the runtime authorization policy.
type PolicyRevision struct {
	Revision   int64
	GroupsJSON json.RawMessage
	RulesJSON  json.RawMessage
	Source     string // "import", "api", "rollback", "admin_cli", or "seed"
	Actor      string
	Comment    string
	SHA256     string // of groups and rules, not of Document
	CreatedAt  time.Time
	// Document is the HuJSON source, with its comments and the keys that Flow
	// does not use. Empty in revisions saved by older versions.
	Document string
	// RolledBackFrom is the revision whose content a rollback restored.
	RolledBackFrom *int64
}
