// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

// ConfigApplyHeader is the header that marks a write as made by config
// apply (see [WithConfigApply]).
const ConfigApplyHeader = "X-Flow-Config-Apply"

type configApplyKey struct{}

// WithConfigApply returns a context whose writes are config-apply writes:
// every request made with it carries [ConfigApplyHeader], so Flow marks the
// objects it creates or updates as deployed from config files. Flow requires
// policy:operate for such writes.
func WithConfigApply(ctx context.Context) context.Context {
	return context.WithValue(ctx, configApplyKey{}, true)
}

// IsConfigApply reports whether ctx was made by [WithConfigApply].
func IsConfigApply(ctx context.Context) bool {
	v, _ := ctx.Value(configApplyKey{}).(bool)
	return v
}

// VocabularyEventInput is one event of a [VocabularyInput].
type VocabularyEventInput struct {
	EventType       string   `json:"event_type"`
	MessageTemplate string   `json:"message_template"`
	MetadataKeys    []string `json:"metadata_keys,omitempty"`
}

// VocabularyInput is the whole content of a vocabulary. Updates replace
// every field (and the events) with it.
type VocabularyInput struct {
	Name         string                 `json:"name"`
	Key          string                 `json:"key,omitempty"`
	Description  string                 `json:"description"`
	ReleaseEvent string                 `json:"release_event"`
	Events       []VocabularyEventInput `json:"events"`
}

func (in VocabularyInput) body() VocabularyInput {
	if in.Events == nil {
		in.Events = []VocabularyEventInput{}
	}
	return in
}

// CreateVocabulary creates a vocabulary (needs vocabulary:write).
func (c *APIClient) CreateVocabulary(ctx context.Context, in VocabularyInput) (*Vocabulary, error) {
	var out Vocabulary
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/vocabularies", in.body(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateVocabulary replaces a vocabulary's fields and events. An empty Key
// keeps the current one.
func (c *APIClient) UpdateVocabulary(ctx context.Context, idOrKey string, in VocabularyInput) (*Vocabulary, error) {
	var out Vocabulary
	if _, err := c.DoJSON(ctx, http.MethodPatch, "/v1/vocabularies/"+url.PathEscape(idOrKey), in.body(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteVocabulary deletes a vocabulary. Flow refuses (409) while a project
// uses it.
func (c *APIClient) DeleteVocabulary(ctx context.Context, idOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, "/v1/vocabularies/"+url.PathEscape(idOrKey), nil, nil)
	return err
}

// TemplateCreate is the body of [APIClient.CreateTemplate]. Steps,
// transitions and hooks are added with [APIClient.UpdateTemplate].
type TemplateCreate struct {
	Name        string          `json:"name"`
	Key         string          `json:"key,omitempty"`
	Description string          `json:"description,omitempty"`
	UIConfig    json.RawMessage `json:"ui_config,omitempty"`
	// Protected needs policy:operate.
	Protected bool `json:"protected,omitempty"`
}

// StepApprovalInput is the approval configuration of a gate [StepInput].
type StepApprovalInput struct {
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

// StepInput is a step as template updates take it. The ID is chosen by the
// client; keep a step's ID to update it in place.
type StepInput struct {
	ID        string             `json:"id"`
	Key       string             `json:"key"`
	Name      string             `json:"name"`
	Type      string             `json:"type"`
	Position  int                `json:"position"`
	Approval  *StepApprovalInput `json:"approval,omitempty"`
	TimedWake *StepTimedWake     `json:"timed_wake,omitempty"`
}

// TransitionInput is a transition as template updates take it.
type TransitionInput struct {
	ID             string `json:"id"`
	Key            string `json:"key"`
	Name           string `json:"name"`
	FromStepID     string `json:"from_step_id"`
	ToStepID       string `json:"to_step_id"`
	Guard          string `json:"guard,omitempty"`
	RequiredRoleID string `json:"required_role_id,omitempty"`
}

// IntegrationHookInput is an integration hook as template updates take it.
type IntegrationHookInput struct {
	TransitionID string          `json:"transition_id"`
	Event        string          `json:"event,omitempty"`
	AdapterType  string          `json:"adapter_type"`
	Action       string          `json:"action"`
	Config       json.RawMessage `json:"config,omitempty"`
}

// TemplatePatch is the body of [APIClient.UpdateTemplate]. Empty strings
// and nil pointers leave a field unchanged; a non-nil list pointer replaces
// the list (an empty one clears it). UIConfig: nil leaves it, JSON null
// clears it, an object replaces it.
type TemplatePatch struct {
	Name             string                  `json:"name,omitempty"`
	Key              string                  `json:"key,omitempty"`
	Description      string                  `json:"description,omitempty"`
	ClearDescription bool                    `json:"clear_description,omitempty"`
	Steps            *[]StepInput            `json:"steps,omitempty"`
	Transitions      *[]TransitionInput      `json:"transitions,omitempty"`
	IntegrationHooks *[]IntegrationHookInput `json:"integration_hooks,omitempty"`
	UIConfig         json.RawMessage         `json:"ui_config,omitempty"`
	// Protected: nil leaves the mark; changing it needs policy:operate.
	Protected *bool `json:"protected,omitempty"`
}

// CreateTemplate creates a template without steps (needs template:write).
func (c *APIClient) CreateTemplate(ctx context.Context, in TemplateCreate) (*Template, error) {
	var out Template
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/templates", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateTemplate patches a template. Steps and transitions are updated in
// place by ID; Flow refuses (409) to drop a step that holds work items, or a
// step or transition that work item history refers to.
func (c *APIClient) UpdateTemplate(ctx context.Context, idOrKey string, in TemplatePatch) (*Template, error) {
	var out Template
	if _, err := c.DoJSON(ctx, http.MethodPatch, "/v1/templates/"+url.PathEscape(idOrKey), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTemplate deletes a template. Flow refuses (409) while instances use
// it.
func (c *APIClient) DeleteTemplate(ctx context.Context, idOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, "/v1/templates/"+url.PathEscape(idOrKey), nil, nil)
	return err
}

// GetProject returns one project, by ID or key.
func (c *APIClient) GetProject(ctx context.Context, idOrKey string) (*Project, error) {
	var out Project
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/projects/"+url.PathEscape(idOrKey), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ProjectCreate is the body of [APIClient.CreateProject]. TemplateID and
// VocabularyID take IDs or keys; an empty VocabularyID means the SDLC
// vocabulary.
type ProjectCreate struct {
	Name                 string `json:"name"`
	Key                  string `json:"key,omitempty"`
	Description          string `json:"description,omitempty"`
	TemplateID           string `json:"template_id,omitempty"`
	ChannelName          string `json:"channel_name"`
	VocabularyID         string `json:"vocabulary_id,omitempty"`
	RetentionDays        *int   `json:"retention_days,omitempty"`
	ChannelAlreadyExists bool   `json:"channel_already_exists,omitempty"`
}

// ProjectPatch is the body of [APIClient.UpdateProject]. Empty fields are
// left unchanged; the Clear flags empty theirs.
type ProjectPatch struct {
	Name               string `json:"name,omitempty"`
	Key                string `json:"key,omitempty"`
	Description        string `json:"description,omitempty"`
	TemplateID         string `json:"template_id,omitempty"`
	ChannelName        string `json:"channel_name,omitempty"`
	VocabularyID       string `json:"vocabulary_id,omitempty"`
	RetentionDays      *int   `json:"retention_days,omitempty"`
	ClearRetentionDays bool   `json:"clear_retention_days,omitempty"`
	ClearDescription   bool   `json:"clear_description,omitempty"`
	ClearTemplateID    bool   `json:"clear_template_id,omitempty"`
}

// CreateProject creates a project (needs project:write).
func (c *APIClient) CreateProject(ctx context.Context, in ProjectCreate) (*Project, error) {
	var out Project
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/projects", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateProject patches a project.
func (c *APIClient) UpdateProject(ctx context.Context, idOrKey string, in ProjectPatch) (*Project, error) {
	var out Project
	if _, err := c.DoJSON(ctx, http.MethodPatch, "/v1/projects/"+url.PathEscape(idOrKey), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteProject deletes a project.
func (c *APIClient) DeleteProject(ctx context.Context, idOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, "/v1/projects/"+url.PathEscape(idOrKey), nil, nil)
	return err
}

// IntegrationConfigInput is an adapter configuration of an instance write.
type IntegrationConfigInput struct {
	AdapterType string          `json:"adapter_type"`
	Config      json.RawMessage `json:"config"`
}

// InstanceCreate is the body of [APIClient.CreateInstance]. TemplateID and
// ProjectID take IDs or keys.
type InstanceCreate struct {
	TemplateID         string                   `json:"template_id"`
	TeamID             string                   `json:"team_id"`
	Lead               string                   `json:"lead,omitempty"`
	ProjectID          string                   `json:"project_id,omitempty"`
	Name               string                   `json:"name"`
	Key                string                   `json:"key,omitempty"`
	IntegrationConfigs []IntegrationConfigInput `json:"integration_configs,omitempty"`
	UIConfig           json.RawMessage          `json:"ui_config,omitempty"`
	Rules              []Rule                   `json:"rules,omitempty"`
	AcceptsItemsFrom   []string                 `json:"accepts_items_from,omitempty"`
	MaxWIP             int                      `json:"max_wip,omitempty"`
	// Protected needs policy:operate.
	Protected bool `json:"protected,omitempty"`
}

// InstancePatch is the body of [APIClient.UpdateInstance]. Empty fields
// are left unchanged; a non-nil IntegrationConfigs replaces the configs (an
// empty one clears them). UIConfig: nil leaves it, JSON null clears it.
// An instance's template can't be changed.
type InstancePatch struct {
	// TeamID and ProjectID (ID or key) move the instance: nil leaves them, an
	// empty ProjectID takes the instance out of its project. Flow refuses the
	// move (409) while open items are in milestones of the old team or project.
	TeamID             *string                   `json:"team_id,omitempty"`
	ProjectID          *string                   `json:"project_id,omitempty"`
	Name               string                    `json:"name,omitempty"`
	Key                string                    `json:"key,omitempty"`
	Status             string                    `json:"status,omitempty"`
	IntegrationConfigs *[]IntegrationConfigInput `json:"integration_configs,omitempty"`
	UIConfig           json.RawMessage           `json:"ui_config,omitempty"`
	// Lead: nil leaves it, an empty string removes it.
	Lead *string `json:"lead,omitempty"`
	// Rules and AcceptsItemsFrom: nil leaves them, a list (even an empty
	// one) replaces them.
	Rules            *[]Rule   `json:"rules,omitempty"`
	AcceptsItemsFrom *[]string `json:"accepts_items_from,omitempty"`
	// MaxWIP: nil leaves it, 0 removes the limit.
	MaxWIP *int `json:"max_wip,omitempty"`
	// Protected: nil leaves the mark; changing it needs policy:operate.
	Protected *bool `json:"protected,omitempty"`
}

// CreateInstance creates a workflow instance (needs instance:write, and
// schedule:write for rules with a wake action).
func (c *APIClient) CreateInstance(ctx context.Context, in InstanceCreate) (*Instance, error) {
	var out Instance
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/instances", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateInstance patches a workflow instance.
func (c *APIClient) UpdateInstance(ctx context.Context, idOrKey string, in InstancePatch) (*Instance, error) {
	var out Instance
	if _, err := c.DoJSON(ctx, http.MethodPatch, "/v1/instances/"+url.PathEscape(idOrKey), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteInstance deletes a workflow instance. Flow refuses (409) while it
// has work items.
func (c *APIClient) DeleteInstance(ctx context.Context, idOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, "/v1/instances/"+url.PathEscape(idOrKey), nil, nil)
	return err
}

// WorkItemRef is the part of a work item that tells where it is.
type WorkItemRef struct {
	ID            string `json:"id"`
	InstanceID    string `json:"instance_id"`
	Title         string `json:"title"`
	CurrentStepID string `json:"current_step_id"`
}

// ListWorkItemRefs returns the work items of an instance (by ID or key),
// whatever their planning band; with a non-empty stepID only those at that
// step.
func (c *APIClient) ListWorkItemRefs(ctx context.Context, instanceIDOrKey, stepID string) ([]WorkItemRef, error) {
	q := url.Values{"horizon": {"all"}}
	if stepID != "" {
		q.Set("step_id", stepID)
	}
	var out []WorkItemRef
	_, err := c.DoJSON(ctx, http.MethodGet, "/v1/instances/"+url.PathEscape(instanceIDOrKey)+"/items?"+q.Encode(), nil, &out)
	return out, err
}

// PolicyReplace is the body of [APIClient.ReplacePolicy].
type PolicyReplace struct {
	// ExpectedRevision makes the write fail (409) unless it is the latest
	// revision.
	ExpectedRevision int64               `json:"expected_revision"`
	Comment          string              `json:"comment,omitempty"`
	Groups           map[string][]string `json:"groups"`
	Flow             []PolicyRule        `json:"flow"`
}

// PolicyRevision is a committed policy revision.
type PolicyRevision struct {
	Revision int64    `json:"revision"`
	Source   string   `json:"source"`
	Actor    string   `json:"actor"`
	Comment  string   `json:"comment,omitempty"`
	SHA256   string   `json:"sha256"`
	Warnings []string `json:"warnings,omitempty"`
}

// ReplacePolicy replaces the whole policy (groups and Flow rules) in one
// revision. Flow requires policy:operate, and policy:super_admin if it changes
// who is a super admin.
func (c *APIClient) ReplacePolicy(ctx context.Context, in PolicyReplace) (*PolicyRevision, error) {
	if in.Groups == nil {
		in.Groups = map[string][]string{}
	}
	if in.Flow == nil {
		in.Flow = []PolicyRule{}
	}
	var out PolicyRevision
	if _, err := c.DoJSON(ctx, http.MethodPut, "/v1/policy", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MarkConfigDeployed marks an object (kind project, vocabulary, template or
// instance; by ID or key) as deployed from config files without changing
// it. Flow requires policy:operate.
func (c *APIClient) MarkConfigDeployed(ctx context.Context, kind, idOrKey string) error {
	_, err := c.DoJSON(ctx, http.MethodPost, "/v1/config/deployed", map[string]string{"kind": kind, "id": idOrKey}, nil)
	return err
}
