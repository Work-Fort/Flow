// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// Project is a project as the REST API returns it.
type Project struct {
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

// VocabularyEvent is one event of a [Vocabulary].
type VocabularyEvent struct {
	ID              string   `json:"id"`
	VocabularyID    string   `json:"vocabulary_id"`
	EventType       string   `json:"event_type"`
	MessageTemplate string   `json:"message_template"`
	MetadataKeys    []string `json:"metadata_keys,omitempty"`
}

// Vocabulary is a vocabulary as the REST API returns it.
type Vocabulary struct {
	ID           string            `json:"id"`
	Key          string            `json:"key"`
	Name         string            `json:"name"`
	Description  string            `json:"description,omitempty"`
	ReleaseEvent string            `json:"release_event,omitempty"`
	Events       []VocabularyEvent `json:"events,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// TemplateSummary is a template as GET /v1/templates lists it, without its
// steps and transitions.
type TemplateSummary struct {
	ID          string          `json:"id"`
	Key         string          `json:"key"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Version     int             `json:"version"`
	UIConfig    json.RawMessage `json:"ui_config"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// StepApproval is the approval configuration of a gate step.
type StepApproval struct {
	Mode              string `json:"mode"`
	RequiredApprovers int    `json:"required_approvers"`
	ApproverRoleID    string `json:"approver_role_id"`
	RejectionStepID   string `json:"rejection_step_id,omitempty"`
	NoSelfApproval    bool   `json:"no_self_approval,omitempty"`
	// Subject ties approvals to one exact action.
	Subject *ApprovalSubject `json:"subject,omitempty"`
	// RequireSignature refuses approvals and rejections without a signature.
	RequireSignature bool `json:"require_signature,omitempty"`
	// AllowNonApproverClose lets callers without the approver role close items
	// from the gate into a terminal step.
	AllowNonApproverClose bool `json:"allow_non_approver_close,omitempty"`
	// HumanOnly lets only a person who signed in themselves approve or reject.
	HumanOnly bool `json:"human_only,omitempty"`
	// AllowedApprovers, when not empty, are the only principals or usernames
	// that may approve or reject.
	AllowedApprovers []string `json:"allowed_approvers,omitempty"`
}

// ApprovalSubject ties the approvals of a gate to one exact action, saved when
// an item enters the gate: either Params, which Flow resolves and checks for
// the kind, or Ref and Details as they are.
type ApprovalSubject struct {
	Kind    string                  `json:"kind" yaml:"kind"`
	Params  map[string]string       `json:"params,omitempty" yaml:"params,omitempty"`
	Ref     string                  `json:"ref,omitempty" yaml:"ref,omitempty"`
	Details []ApprovalSubjectDetail `json:"details,omitempty" yaml:"details,omitempty"`
}

// ApprovalSubjectDetail is one line shown to the approver.
type ApprovalSubjectDetail struct {
	Key   string `json:"key" yaml:"key"`
	Label string `json:"label" yaml:"label"`
	Value string `json:"value" yaml:"value"`
}

// Step is a step of a [Template].
type Step struct {
	ID         string         `json:"id"`
	TemplateID string         `json:"template_id"`
	Key        string         `json:"key"`
	Name       string         `json:"name"`
	Type       string         `json:"type"`
	Position   int            `json:"position"`
	Approval   *StepApproval  `json:"approval,omitempty"`
	TimedWake  *StepTimedWake `json:"timed_wake,omitempty"`
}

// StepTimedWake arms a one-shot wake of a work item at its step, at the time
// a field of the item holds.
type StepTimedWake struct {
	// AtField is the item field with the wake time (RFC 3339, or
	// YYYY-MM-DD when DefaultTimeUTC is set).
	AtField string `json:"at_field"`
	// DefaultTimeUTC (HH:MM) is the time of day bare dates resolve to.
	DefaultTimeUTC string `json:"default_time_utc,omitempty"`
	// AgentID is the agent to wake; empty is the item's assignee.
	AgentID string `json:"agent_id,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	// OnlyInStep (default true) cancels the wake when the item leaves the
	// step.
	OnlyInStep *bool `json:"only_in_step,omitempty"`
}

// Transition is a transition of a [Template].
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

// IntegrationHook is an integration hook of a [Template].
type IntegrationHook struct {
	ID           string          `json:"id,omitempty"`
	TemplateID   string          `json:"template_id,omitempty"`
	TransitionID string          `json:"transition_id"`
	Event        string          `json:"event,omitempty"`
	AdapterType  string          `json:"adapter_type"`
	Action       string          `json:"action"`
	Config       json.RawMessage `json:"config,omitempty"`
}

// Template is a template with its steps, transitions and hooks, as
// GET /v1/templates/{id} returns it.
type Template struct {
	ID               string            `json:"id"`
	Key              string            `json:"key"`
	Name             string            `json:"name"`
	Description      string            `json:"description"`
	Version          int               `json:"version"`
	Steps            []Step            `json:"steps"`
	Transitions      []Transition      `json:"transitions"`
	IntegrationHooks []IntegrationHook `json:"integration_hooks,omitempty"`
	UIConfig         json.RawMessage   `json:"ui_config"`
	// Protected: only policy:operate may change the template.
	Protected bool      `json:"protected,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IntegrationConfig is an adapter configuration of an [Instance].
type IntegrationConfig struct {
	ID          string          `json:"id,omitempty"`
	InstanceID  string          `json:"instance_id,omitempty"`
	AdapterType string          `json:"adapter_type"`
	Config      json.RawMessage `json:"config"`
}

// Instance is a workflow instance as the REST API returns it.
type Instance struct {
	ID              string `json:"id"`
	Key             string `json:"key"`
	TemplateID      string `json:"template_id"`
	TemplateVersion int    `json:"template_version"`
	TeamID          string `json:"team_id"`
	// Lead is the Hive agent ID of the agent Flow wakes when an item enters a
	// gate or review step.
	Lead               string              `json:"lead,omitempty"`
	ProjectID          string              `json:"project_id,omitempty"`
	Name               string              `json:"name"`
	Status             string              `json:"status"`
	IntegrationConfigs []IntegrationConfig `json:"integration_configs,omitempty"`
	UIConfig           json.RawMessage     `json:"ui_config"`
	// Rules are the instance's rules. A release_hook integration config
	// runs as a built-in rule preset and is not listed here.
	Rules []Rule `json:"rules,omitempty"`
	// AcceptsItemsFrom lists the keys of the instances whose rules may
	// create items in this one.
	AcceptsItemsFrom []string `json:"accepts_items_from,omitempty"`
	// MaxWIP is how many items may be active (past the first step and not at
	// a final one) at once; 0 is no limit.
	MaxWIP int `json:"max_wip,omitempty"`
	// Protected: only policy:operate may change the instance.
	Protected bool      `json:"protected,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Rule is an instance rule (domain.InstanceRule): when its trigger (On) happens and its filter
// (When, CEL) passes, Flow runs its actions (Do) once per event. See
// docs/rules.md.
type Rule = domain.InstanceRule

// RuleAction is one action of a [Rule]; exactly one kind is set.
type RuleAction = domain.RuleAction

// The kinds of [RuleAction].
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

// RuleRun is one run of an instance rule, as GET
// /v1/instances/{id}/rule-runs returns it.
type RuleRun struct {
	ID        string    `json:"id"`
	RuleKey   string    `json:"rule_key"`
	EventID   string    `json:"event_id"`
	Trigger   string    `json:"trigger"`
	Status    string    `json:"status"`
	Attempts  int       `json:"attempts"`
	Error     string    `json:"error,omitempty"`
	Warnings  []string  `json:"warnings,omitempty"`
	Retries   int       `json:"retries,omitempty"`
	Depth     int       `json:"depth"`
	ItemIDs   []string  `json:"item_ids,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ListRuleRuns returns the most recent runs of an instance's rules,
// newest first (limit 0: the server's default).
func (c *APIClient) ListRuleRuns(ctx context.Context, idOrKey string, limit int) ([]RuleRun, error) {
	path := "/v1/instances/" + url.PathEscape(idOrKey) + "/rule-runs"
	if limit > 0 {
		path += "?limit=" + strconv.Itoa(limit)
	}
	var out []RuleRun
	if _, err := c.DoJSON(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// RetryRuleRun starts a run that failed, or succeeded with warnings, again in
// the background; ListRuleRuns shows the outcome.
func (c *APIClient) RetryRuleRun(ctx context.Context, idOrKey, runID string) error {
	_, err := c.DoJSON(ctx, http.MethodPost, "/v1/instances/"+url.PathEscape(idOrKey)+"/rule-runs/"+url.PathEscape(runID)+"/retry", nil, nil)
	return err
}

// PolicyRule is one rule of the "flow" section of the policy.
type PolicyRule struct {
	ID           string   `json:"id,omitempty"`
	Description  string   `json:"description,omitempty"`
	Project      string   `json:"project"`
	Instances    []string `json:"instances,omitempty"`
	Principals   []string `json:"principals"`
	Capabilities []string `json:"capabilities"`
}

// Policy is the active policy as GET /v1/policy returns it.
type Policy struct {
	Revision        int64               `json:"revision"`
	Source          string              `json:"source"`
	SHA256          string              `json:"sha256,omitempty"`
	Groups          map[string][]string `json:"groups"`
	Flow            []PolicyRule        `json:"flow"`
	ProtectedGroups []string            `json:"protected_groups"`
}

// ListProjects returns every project the caller may read.
func (c *APIClient) ListProjects(ctx context.Context) ([]Project, error) {
	var out []Project
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/projects", nil, &out)
	return out, err
}

// ListVocabularies returns every vocabulary, with its events.
func (c *APIClient) ListVocabularies(ctx context.Context) ([]Vocabulary, error) {
	var out []Vocabulary
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/vocabularies", nil, &out)
	return out, err
}

// ListTemplates returns every template, without steps and transitions; see
// [APIClient.GetTemplate].
func (c *APIClient) ListTemplates(ctx context.Context) ([]TemplateSummary, error) {
	var out []TemplateSummary
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/templates", nil, &out)
	return out, err
}

// GetTemplate returns one template, by ID or key, with its steps,
// transitions and integration hooks.
func (c *APIClient) GetTemplate(ctx context.Context, idOrKey string) (*Template, error) {
	var out Template
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/templates/"+url.PathEscape(idOrKey), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetInstance returns one workflow instance, by ID or key, with its
// integration configs (which ListInstances leaves out).
func (c *APIClient) GetInstance(ctx context.Context, idOrKey string) (*Instance, error) {
	var out Instance
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/instances/"+url.PathEscape(idOrKey), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ListInstances returns every workflow instance, without integration
// configs; see [APIClient.GetInstance].
func (c *APIClient) ListInstances(ctx context.Context) ([]Instance, error) {
	var out []Instance
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/instances", nil, &out)
	return out, err
}

// GetPolicy returns the active policy. Reading it needs policy:read; without
// it the error is an *APIError with status 403 (see [IsForbidden]).
func (c *APIClient) GetPolicy(ctx context.Context) (*Policy, error) {
	var out Policy
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/policy", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// IsForbidden reports whether err is an *APIError with status 403.
func IsForbidden(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}
