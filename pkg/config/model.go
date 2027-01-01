// SPDX-License-Identifier: Apache-2.0

// Package config is Flow's declarative configuration ("config as code"): a
// model of the objects an operator declares in files, and the engine that
// compares them with a live Flow.
//
//   - [Load] reads YAML or JSON files and directories into a [Config] and
//     validates it.
//   - [Export] reads a live Flow's configuration through pkg/client into a
//     [Config].
//   - [Plan] compares a desired [Config] with a live one and lists the
//     creates, updates and deletes that would make live match desired.
//   - [Apply] carries out a plan through pkg/client, in dependency order,
//     stopping at the first error. Deletes and destructive updates are
//     refused unless explicitly allowed.
//
// Load, Export and Plan are read-only; only Apply writes to Flow. Flow marks
// the objects Apply writes as deployed from config files: hand edits of them
// need policy:operate and show as drift in the next plan. There is no "managed"
// flag in the files.
//
// Declared kinds are projects, vocabularies, workflow templates, instances
// (with their rules and accepts_items_from) and the policy. Objects are identified by their key, never by the IDs Flow
// assigns; steps and transitions by their key within their template. Work
// items, history, approvals given, audit logs, API keys, secrets and
// milestones are runtime data and are not declared.
//
// Flow's built-in templates (see [BuiltinTemplateKeys]) are read-only: they
// can't be declared, are left out of exports and are never planned, but
// projects and instances may refer to them by key.
package config

import (
	"fmt"
	"slices"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/pkg/client"
)

// Config is a declared (or exported) Flow configuration.
type Config struct {
	Projects     []Project    `json:"projects,omitempty" yaml:"projects,omitempty"`
	Vocabularies []Vocabulary `json:"vocabularies,omitempty" yaml:"vocabularies,omitempty"`
	Templates    []Template   `json:"templates,omitempty" yaml:"templates,omitempty"`
	Instances    []Instance   `json:"instances,omitempty" yaml:"instances,omitempty"`
	// Policy is the policy's groups and Flow rules. Nil means the policy is
	// not managed: Plan leaves it alone.
	Policy *Policy `json:"policy,omitempty" yaml:"policy,omitempty"`
	// Skipped lists the live objects that Export could not export. They exist
	// but are not declared here, so Plan leaves them alone instead of
	// proposing to delete them. An object that is also declared is managed as
	// usual.
	Skipped []SkippedObject `json:"skipped,omitempty" yaml:"skipped,omitempty"`
	// Unresolved lists the references that Export could not resolve to a key.
	// Their fields hold the raw ID, which is only valid if it is listed here.
	// Plan leaves such a reference as it is in the live configuration. An
	// entry whose field no longer holds the ID is ignored.
	Unresolved []UnresolvedReference `json:"unresolved,omitempty" yaml:"unresolved,omitempty"`
}

// SkippedObject is an object left out of an export, and why.
type SkippedObject struct {
	Kind   Kind   `json:"kind" yaml:"kind"`
	Key    string `json:"key" yaml:"key"`
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

func (s SkippedObject) String() string {
	return fmt.Sprintf("%s: %s", objectLabel(s.Kind, s.Key), s.Reason)
}

// objectLabel names an object in messages; the policy is a single object.
func objectLabel(kind Kind, key string) string {
	if kind == KindPolicy {
		return string(kind)
	}
	return fmt.Sprintf("%s %q", kind, key)
}

// Project is a declared project.
type Project struct {
	Key         string `json:"key" yaml:"key"`
	Name        string `json:"name" yaml:"name"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	// Template is the key of the project's default template, if any.
	Template    string `json:"template,omitempty" yaml:"template,omitempty"`
	ChannelName string `json:"channel_name" yaml:"channel_name"`
	// Vocabulary is the key of the project's vocabulary, if any.
	Vocabulary    string `json:"vocabulary,omitempty" yaml:"vocabulary,omitempty"`
	RetentionDays *int   `json:"retention_days,omitempty" yaml:"retention_days,omitempty"`
}

// Vocabulary is a declared vocabulary.
type Vocabulary struct {
	Key          string            `json:"key" yaml:"key"`
	Name         string            `json:"name" yaml:"name"`
	Description  string            `json:"description,omitempty" yaml:"description,omitempty"`
	ReleaseEvent string            `json:"release_event,omitempty" yaml:"release_event,omitempty"`
	Events       []VocabularyEvent `json:"events,omitempty" yaml:"events,omitempty"`
}

// VocabularyEvent is one event of a vocabulary, identified by its type.
type VocabularyEvent struct {
	EventType       string   `json:"event_type" yaml:"event_type"`
	MessageTemplate string   `json:"message_template" yaml:"message_template"`
	MetadataKeys    []string `json:"metadata_keys,omitempty" yaml:"metadata_keys,omitempty"`
}

// Template is a declared workflow template.
type Template struct {
	Key              string            `json:"key" yaml:"key"`
	Name             string            `json:"name" yaml:"name"`
	Description      string            `json:"description,omitempty" yaml:"description,omitempty"`
	Steps            []Step            `json:"steps,omitempty" yaml:"steps,omitempty"`
	Transitions      []Transition      `json:"transitions,omitempty" yaml:"transitions,omitempty"`
	IntegrationHooks []IntegrationHook `json:"integration_hooks,omitempty" yaml:"integration_hooks,omitempty"`
	// UIConfig is an opaque, client-owned JSON object (or nil).
	// Protected lets only policy:operate change the template.
	Protected bool `json:"protected,omitempty" yaml:"protected,omitempty"`
	UIConfig  any  `json:"ui_config,omitempty" yaml:"ui_config,omitempty"`
}

// Step is a step of a template, identified by its key within the template.
type Step struct {
	Key      string    `json:"key" yaml:"key"`
	Name     string    `json:"name" yaml:"name"`
	Type     string    `json:"type" yaml:"type"`
	Position int       `json:"position" yaml:"position"`
	Approval *Approval `json:"approval,omitempty" yaml:"approval,omitempty"`
	// TimedWake arms a wake of an item while it is at the step.
	TimedWake *TimedWake `json:"timed_wake,omitempty" yaml:"timed_wake,omitempty"`
}

// TimedWake arms a one-shot wake of a work item at its step, at the time a
// field of the item holds.
type TimedWake struct {
	// AtField is the item field with the wake time (RFC 3339, or
	// YYYY-MM-DD when DefaultTimeUTC is set).
	AtField string `json:"at_field" yaml:"at_field"`
	// DefaultTimeUTC (HH:MM) is the time of day bare dates resolve to.
	DefaultTimeUTC string `json:"default_time_utc,omitempty" yaml:"default_time_utc,omitempty"`
	// AgentID is the agent to wake; empty is the item's assignee.
	AgentID string `json:"agent_id,omitempty" yaml:"agent_id,omitempty"`
	Prompt  string `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	// OnlyInStep (default true) cancels the wake when the item leaves the
	// step.
	OnlyInStep *bool `json:"only_in_step,omitempty" yaml:"only_in_step,omitempty"`
}

// Approval is the approval configuration of a gate step.
type Approval struct {
	Mode              string `json:"mode" yaml:"mode"`
	RequiredApprovers int    `json:"required_approvers" yaml:"required_approvers"`
	// ApproverRoleID is a role ID from the identity provider (Hive), not a
	// Flow object, so it is kept as is.
	ApproverRoleID string `json:"approver_role_id,omitempty" yaml:"approver_role_id,omitempty"`
	// RejectionStep is the key of the step a rejection sends items to.
	RejectionStep  string `json:"rejection_step,omitempty" yaml:"rejection_step,omitempty"`
	NoSelfApproval bool   `json:"no_self_approval,omitempty" yaml:"no_self_approval,omitempty"`
	// Subject ties approvals to one exact action.
	Subject *client.ApprovalSubject `json:"subject,omitempty" yaml:"subject,omitempty"`
	// RequireSignature refuses approvals and rejections without a signature.
	RequireSignature bool `json:"require_signature,omitempty" yaml:"require_signature,omitempty"`
	// AllowNonApproverClose lets callers without the approver role close items
	// from the gate into a terminal step.
	AllowNonApproverClose bool `json:"allow_non_approver_close,omitempty" yaml:"allow_non_approver_close,omitempty"`
	// HumanOnly lets only a person who signed in themselves approve or reject.
	HumanOnly bool `json:"human_only,omitempty" yaml:"human_only,omitempty"`
	// AllowedApprovers, when not empty, are the only principals or usernames
	// that may approve or reject.
	AllowedApprovers []string `json:"allowed_approvers,omitempty" yaml:"allowed_approvers,omitempty"`
}

// Transition is a transition of a template, identified by its key within the
// template. From and To are step keys.
type Transition struct {
	Key   string `json:"key" yaml:"key"`
	Name  string `json:"name" yaml:"name"`
	From  string `json:"from" yaml:"from"`
	To    string `json:"to" yaml:"to"`
	Guard string `json:"guard,omitempty" yaml:"guard,omitempty"`
	// RequiredRoleID is a role ID from the identity provider, kept as is.
	RequiredRoleID string `json:"required_role_id,omitempty" yaml:"required_role_id,omitempty"`
}

// IntegrationHook is an integration hook of a template. Transition is the
// key of the transition it fires on.
type IntegrationHook struct {
	Transition  string `json:"transition,omitempty" yaml:"transition,omitempty"`
	Event       string `json:"event,omitempty" yaml:"event,omitempty"`
	AdapterType string `json:"adapter_type" yaml:"adapter_type"`
	Action      string `json:"action" yaml:"action"`
	Config      any    `json:"config,omitempty" yaml:"config,omitempty"`
}

// Instance is a declared workflow instance.
type Instance struct {
	Key  string `json:"key" yaml:"key"`
	Name string `json:"name" yaml:"name"`
	// Template is the key of the instance's template (may be a built-in).
	Template string `json:"template" yaml:"template"`
	// Project is the key of the instance's project, if any.
	Project string `json:"project,omitempty" yaml:"project,omitempty"`
	TeamID  string `json:"team_id" yaml:"team_id"`
	// Lead is the Hive agent ID of the agent Flow wakes when an item enters a
	// gate or review step.
	Lead string `json:"lead,omitempty" yaml:"lead,omitempty"`
	// Status is active, paused, completed or archived; empty means active.
	Status             string              `json:"status,omitempty" yaml:"status,omitempty"`
	IntegrationConfigs []IntegrationConfig `json:"integration_configs,omitempty" yaml:"integration_configs,omitempty"`
	UIConfig           any                 `json:"ui_config,omitempty" yaml:"ui_config,omitempty"`
	// Rules are the instance's rules, identified by their key within the
	// instance. create_item actions name other instances by key; those
	// must list this instance in AcceptsItemsFrom.
	Rules []Rule `json:"rules,omitempty" yaml:"rules,omitempty"`
	// AcceptsItemsFrom lists the keys of the instances whose rules may
	// create items in this one.
	AcceptsItemsFrom []string `json:"accepts_items_from,omitempty" yaml:"accepts_items_from,omitempty"`
	// MaxWIP is how many items may be active (past the first step and not at
	// Protected lets only policy:operate change the instance.
	Protected bool `json:"protected,omitempty" yaml:"protected,omitempty"`
	// a final one) at once; 0 is no limit.
	MaxWIP int `json:"max_wip,omitempty" yaml:"max_wip,omitempty"`
}

// Rule is an instance rule (see the rules engine design,
// docs/2026-12-16-rules-and-config-as-code-design.md). It is the same type
// as client.Rule.
type Rule = domain.InstanceRule

// RuleAction is one action of a [Rule].
type RuleAction = domain.RuleAction

// The kinds of [RuleAction], the same types as in client.
type (
	RuleCreateItem   = domain.RuleCreateItem
	RuleTransition   = domain.RuleTransition
	RuleUpdateFields = domain.RuleUpdateFields
	RulePost         = domain.RulePost
	RuleLink         = domain.RuleLink
	RuleGateCard     = domain.RuleGateCard
	// RuleGateCardOption is one option of a [RuleGateCard].
	RuleGateCardOption = domain.RuleGateCardOption
)

// IntegrationConfig is an adapter configuration of an instance.
type IntegrationConfig struct {
	AdapterType string `json:"adapter_type" yaml:"adapter_type"`
	Config      any    `json:"config,omitempty" yaml:"config,omitempty"`
}

// Policy is the declared policy: groups and Flow rules (the document behind
// /v1/policy).
type Policy struct {
	Groups map[string][]string `json:"groups,omitempty" yaml:"groups,omitempty"`
	Rules  []PolicyRule        `json:"rules,omitempty" yaml:"rules,omitempty"`
}

// PolicyRule is one Flow policy rule. A rule names its project either by
// ProjectKey (a declared project, resolved to its ID by Flow-side tooling)
// or by Project, a raw pattern as policy rules take it ("*", "self", a
// project name or a glob). Exactly one of them is set.
type PolicyRule struct {
	// ID is the rule's stable ID. Optional: a rule without one is matched
	// with a live rule by its content.
	ID          string `json:"id,omitempty" yaml:"id,omitempty"`
	Description string `json:"description,omitempty" yaml:"description,omitempty"`
	ProjectKey  string `json:"project_key,omitempty" yaml:"project_key,omitempty"`
	Project     string `json:"project,omitempty" yaml:"project,omitempty"`
	// Instances limits the rule to these instances of the project, by key
	// (applied as the instance's ID) or ID. Empty means every instance.
	Instances    []string `json:"instances,omitempty" yaml:"instances,omitempty"`
	Principals   []string `json:"principals" yaml:"principals"`
	Capabilities []string `json:"capabilities" yaml:"capabilities"`
}

// Kind is a kind of declared object.
type Kind string

// The declared kinds, in dependency order: each may refer to the ones
// before it.
const (
	KindVocabulary Kind = "vocabulary"
	KindTemplate   Kind = "template"
	KindProject    Kind = "project"
	KindInstance   Kind = "instance"
	KindPolicy     Kind = "policy"
)

// Kinds lists the declared kinds in dependency order: creates and updates
// go in this order, deletes in reverse.
var Kinds = []Kind{KindVocabulary, KindTemplate, KindProject, KindInstance, KindPolicy}

// PolicyKey is the key of the policy, which is a single object.
const PolicyKey = "policy"

// BuiltinTemplateKeys lists the keys of Flow's built-in templates, sorted.
func BuiltinTemplateKeys() []string {
	keys := make([]string, 0, len(domain.BuiltinTemplateKeys))
	for _, k := range domain.BuiltinTemplateKeys {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// IsBuiltinTemplateKey reports whether key names one of Flow's built-in,
// read-only templates.
func IsBuiltinTemplateKey(key string) bool {
	for _, k := range domain.BuiltinTemplateKeys {
		if k == key {
			return true
		}
	}
	return false
}

func isBuiltinTemplateID(id string) bool {
	_, ok := domain.BuiltinTemplateKeys[id]
	return ok
}
