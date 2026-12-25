// SPDX-License-Identifier: Apache-2.0
package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"time"
)

// ScheduleWorkItem is the work item a schedule creates on every run. Title
// and Description may use {{schedule.name}}, {{date}}, {{time}} and
// {{fired_at}} (UTC).
type ScheduleWorkItem struct {
	InstanceID  string         `json:"instance_id,omitempty"`
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	Priority    string         `json:"priority,omitempty"`
	AssignedTo  string         `json:"assigned_to,omitempty"`
	Fields      map[string]any `json:"fields,omitempty"`
	SkipIfOpen  bool           `json:"skip_if_open,omitempty"`
}

// Schedule is a centrally managed heartbeat.
type Schedule struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	AgentID      string            `json:"agent_id"`
	ProjectID    string            `json:"project_id,omitempty"`
	InstanceID   string            `json:"instance_id,omitempty"`
	CronExpr     string            `json:"cron_expr,omitempty"`
	Interval     string            `json:"interval,omitempty"`
	RunAt        *time.Time        `json:"run_at,omitempty"`
	Prompt       string            `json:"prompt,omitempty"`
	Target       string            `json:"target,omitempty"`
	Enabled      bool              `json:"enabled"`
	NextRunAt    *time.Time        `json:"next_run_at,omitempty"`
	LastFiredAt  *time.Time        `json:"last_fired_at,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	Payload      map[string]any    `json:"payload,omitempty"`
	Metadata     map[string]any    `json:"metadata,omitempty"`
	WorkItem     *ScheduleWorkItem `json:"work_item,omitempty"`
	WorkItemID   string            `json:"work_item_id,omitempty"`
	OnlyInStepID string            `json:"only_in_step_id,omitempty"`
	CreatedBy    string            `json:"created_by,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

// ScheduleInput is the body of [APIClient.CreateSchedule] and
// [APIClient.UpdateSchedule]. On update, nil fields keep their value.
type ScheduleInput struct {
	Name          *string           `json:"name,omitempty"`
	AgentID       *string           `json:"agent_id,omitempty"`
	ProjectID     *string           `json:"project_id,omitempty"`
	InstanceID    *string           `json:"instance_id,omitempty"`
	CronExpr      *string           `json:"cron_expr,omitempty"`
	Interval      *string           `json:"interval,omitempty"`
	RunAt         *time.Time        `json:"run_at,omitempty"`
	Prompt        *string           `json:"prompt,omitempty"`
	Target        *string           `json:"target,omitempty"`
	Enabled       *bool             `json:"enabled,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"`
	Payload       map[string]any    `json:"payload,omitempty"`
	Metadata      map[string]any    `json:"metadata,omitempty"`
	WorkItem      *ScheduleWorkItem `json:"work_item,omitempty"`
	ClearWorkItem bool              `json:"clear_work_item,omitempty"`
	WorkItemID    *string           `json:"work_item_id,omitempty"`
	OnlyInStepID  *string           `json:"only_in_step_id,omitempty"`
}

// ScheduleFilter selects schedules; empty fields match everything.
type ScheduleFilter struct {
	AgentID    string
	ProjectID  string
	InstanceID string
	Name       string
	WorkItemID string
	// Enabled is "true", "false" or "" (both).
	Enabled string
}

// ListSchedules returns the schedules the caller may see.
func (c *APIClient) ListSchedules(ctx context.Context, f ScheduleFilter) ([]Schedule, error) {
	q := url.Values{}
	for k, v := range map[string]string{
		"agent_id": f.AgentID, "project_id": f.ProjectID, "instance_id": f.InstanceID,
		"name": f.Name, "work_item_id": f.WorkItemID, "enabled": f.Enabled,
	} {
		if v != "" {
			q.Set(k, v)
		}
	}
	p := "/v1/schedules"
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	var out struct {
		Schedules []Schedule `json:"schedules"`
	}
	_, err := c.DoJSON(ctx, http.MethodGet, p, nil, &out)
	return out.Schedules, err
}

// GetSchedule returns a schedule.
func (c *APIClient) GetSchedule(ctx context.Context, id string) (*Schedule, error) {
	var out Schedule
	if _, err := c.DoJSON(ctx, http.MethodGet, "/v1/schedules/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSchedule creates a schedule.
func (c *APIClient) CreateSchedule(ctx context.Context, in ScheduleInput) (*Schedule, error) {
	var out Schedule
	if _, err := c.DoJSON(ctx, http.MethodPost, "/v1/schedules", in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// UpdateSchedule changes a schedule.
func (c *APIClient) UpdateSchedule(ctx context.Context, id string, in ScheduleInput) (*Schedule, error) {
	var out Schedule
	if _, err := c.DoJSON(ctx, http.MethodPatch, "/v1/schedules/"+url.PathEscape(id), in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteSchedule deletes a schedule.
func (c *APIClient) DeleteSchedule(ctx context.Context, id string) error {
	_, err := c.DoJSON(ctx, http.MethodDelete, "/v1/schedules/"+url.PathEscape(id), nil, nil)
	return err
}

// ApproveInput is the body of [APIClient.ApproveWorkItem].
type ApproveInput struct {
	AgentID string `json:"agent_id,omitempty"`
	Comment string `json:"comment,omitempty"`
	// FieldsPatch is merged onto the item's fields with the approval (a
	// null value deletes a key), before the item advances.
	FieldsPatch map[string]json.RawMessage `json:"fields_patch,omitempty"`
	// TransitionID is the gate's approval transition (ID or key) to take
	// once the threshold is met.
	TransitionID string `json:"transition_id,omitempty"`
	// SubjectDigest is the digest of the approval subject the approver saw;
	// a gate that has one needs it.
	SubjectDigest string `json:"subject_digest,omitempty"`
	// Signature is what the approver's device signed; a gate may require it.
	Signature *ApprovalSignature `json:"signature,omitempty"`
}

// ApprovalSignature is a signature over a decision. Flow stores and returns it
// unchanged and never verifies it. All fields are set.
type ApprovalSignature struct {
	KeyID     string `json:"key_id"`
	Algorithm string `json:"algorithm"`
	Statement []byte `json:"statement"`
	Signature []byte `json:"signature"`
}

// ApproveWorkItem approves a work item at a gate step and returns the item
// as JSON.
func (c *APIClient) ApproveWorkItem(ctx context.Context, id string, in ApproveInput) (json.RawMessage, error) {
	var out json.RawMessage
	_, err := c.DoJSON(ctx, http.MethodPost, "/v1/items/"+url.PathEscape(id)+"/approve", in, &out)
	return out, err
}
