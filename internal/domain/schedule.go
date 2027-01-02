// SPDX-License-Identifier: Apache-2.0
package domain

import (
	"context"
	"encoding/json"
	"time"
)

// Wake reasons. Reason is open: other values are stored and delivered as is.
const (
	// WakeReasonSchedule: a schedule fired; Prompt carries the turn text.
	WakeReasonSchedule = "schedule"
	// WakeReasonMention: the agent was mentioned in chat. These wakes carry
	// no prompt, so that the chat replay does not trigger the turn twice.
	WakeReasonMention = "mention"
	// WakeReasonChannelMessage: a person posted in a channel whose posts wake
	// the agent, without mentioning it. The agent reads the post in chat.
	WakeReasonChannelMessage = "channel_message"
	// WakeReasonManual: someone woke the agent by hand.
	WakeReasonManual = "manual"
	// WakeReasonWork: work waits for the agent: an item was assigned to it, or
	// one entered a gate or review step of an instance it leads.
	WakeReasonWork = "work"
	// WakeReasonResourceShare: a resource was shared with the agent, or taken
	// back. Flow writes the prompt itself.
	WakeReasonResourceShare = "resource_share"
)

// Events of a WakeReasonWork wake, in its context's "event".
const (
	WorkWakeAssigned = "assigned"
	WorkWakeReview   = "review"
)

// DefaultWakeTTL is how long an unacknowledged wake waits for its agent.
const DefaultWakeTTL = 24 * time.Hour

// Audit events of the schedules.
const (
	AuditEventScheduleFired          AuditEventType = "schedule_fired"
	AuditEventScheduleSuppressed     AuditEventType = "schedule_suppressed"
	AuditEventScheduleDeliveryFailed AuditEventType = "schedule_delivery_failed"
)

// Schedule is a centrally managed heartbeat. Exactly one of CronExpr,
// Interval and RunAt is set.
type Schedule struct {
	ID   string
	Name string
	// AgentID is the canonical Hive agent ID the schedule wakes.
	AgentID    string
	ProjectID  string
	InstanceID string
	// CronExpr is a 5-field cron expression evaluated in UTC.
	CronExpr string
	Interval time.Duration
	// RunAt is the fire time of a one-shot schedule.
	RunAt *time.Time
	// Prompt is the text of the turn the wake starts.
	Prompt string
	// Target is an open delivery target. An http(s) URL receives a signed
	// schedule.fired Standard Webhook on every firing.
	Target  string
	Enabled bool
	// NextRunAt is nil while the schedule is disabled or a one-shot has fired.
	NextRunAt   *time.Time
	LastFiredAt *time.Time
	Labels      map[string]string
	// Payload is delivered with every firing; Metadata is not. Both are JSON
	// objects or nil.
	Payload  json.RawMessage
	Metadata json.RawMessage
	// WorkItem, when set, makes every run create (and log) a work item
	// before the agent is woken.
	WorkItem *ScheduleWorkItem
	// WorkItemID binds the schedule to one work item: it fires for that item
	// and is cancelled when the item reaches a terminal step.
	WorkItemID string
	// OnlyInStepID, with WorkItemID, limits the schedule to the time the item
	// is at this step: it is cancelled when the item leaves it.
	OnlyInStepID string
	CreatedBy    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// ScheduleWorkItem is the work item a schedule creates on every run. Title
// and Description may use {{schedule.name}}, {{date}} (YYYY-MM-DD, UTC),
// {{time}} (HH:MM, UTC) and {{fired_at}} (RFC 3339).
type ScheduleWorkItem struct {
	// InstanceID is the workflow instance the item is created in; empty is
	// the schedule's InstanceID.
	InstanceID  string `json:"instance_id,omitempty"`
	Title       string `json:"title"`
	Description string `json:"description,omitempty"`
	// Priority defaults to normal.
	Priority string `json:"priority,omitempty"`
	// AssignedTo defaults to the schedule's agent.
	AssignedTo string `json:"assigned_to,omitempty"`
	// Fields are set on the item, with schedule_id, schedule_name and
	// fired_at.
	Fields map[string]any `json:"fields,omitempty"`
	// SkipIfOpen skips a run (no item, no wake) while an item this schedule
	// created is still open in the target instance.
	SkipIfOpen bool `json:"skip_if_open,omitempty"`
}

// Labels of the schedules Flow manages itself.
const (
	// ScheduleLabelManaged marks a schedule Flow manages; its value says why.
	ScheduleLabelManaged = "flow.managed"
	// ScheduleManagedTimedWake is the value of ScheduleLabelManaged on the
	// schedules a template step's timed_wake arms.
	ScheduleManagedTimedWake = "timed_wake"
)

// ScheduleFilter selects schedules; empty fields match everything.
type ScheduleFilter struct {
	AgentID    string
	ProjectID  string
	InstanceID string
	Name       string
	WorkItemID string
	Enabled    *bool
}

// AgentWake is a request to wake an agent, waiting for the agent's runner to
// acknowledge it.
type AgentWake struct {
	// Seq orders the wakes; it only grows.
	Seq        int64
	WakeID     string
	AgentID    string
	ScheduleID string
	// WorkItemID is the work item the wake is for, if any. Pending wakes of
	// one schedule only replace each other when they are for the same item.
	WorkItemID string
	Name       string
	Reason     string
	Prompt     string
	FiredAt    time.Time
	Labels     map[string]string
	// Context is a JSON object or nil.
	Context json.RawMessage
	// OnlineOnly: the wake is only for an open wake stream. It never starts the
	// agent.
	OnlineOnly bool
	AckedAt    *time.Time
	ExpiresAt  time.Time
	CreatedAt  time.Time
}

// ScheduleStore keeps the schedules and the wakes waiting for their agents.
type ScheduleStore interface {
	// CreateSchedule returns ErrAlreadyExists when the ID is taken.
	CreateSchedule(ctx context.Context, s *Schedule) error
	// GetSchedule returns ErrNotFound when there is no such schedule.
	GetSchedule(ctx context.Context, id string) (*Schedule, error)
	// ListSchedules returns the matching schedules, oldest first.
	ListSchedules(ctx context.Context, f ScheduleFilter) ([]*Schedule, error)
	// UpdateSchedule replaces every field but ID, CreatedBy and CreatedAt.
	UpdateSchedule(ctx context.Context, s *Schedule) error
	DeleteSchedule(ctx context.Context, id string) error
	// ListDueSchedules returns up to limit enabled schedules whose NextRunAt
	// is at or before now, the most overdue first.
	ListDueSchedules(ctx context.Context, now time.Time, limit int) ([]*Schedule, error)
	// ClaimScheduleRun records a run of s that was due at dueAt: it sets
	// NextRunAt, Enabled and, unless lastFiredAt is nil, LastFiredAt, but
	// only while the stored schedule is enabled and still due at dueAt. It
	// reports whether it did, so that a run is taken once even when the
	// schedule changed meanwhile or another Flow took it.
	ClaimScheduleRun(ctx context.Context, id string, dueAt time.Time, next, lastFiredAt *time.Time, enabled bool) (bool, error)

	// EnqueueAgentWake stores w and sets its Seq and CreatedAt. When
	// supersede is set and w has a ScheduleID, the pending wakes of the same
	// agent, schedule and work item (none counts as one) are acknowledged
	// first, so that one stays pending.
	EnqueueAgentWake(ctx context.Context, w *AgentWake, supersede bool) error
	// GetAgentWake returns ErrNotFound when there is no such wake.
	GetAgentWake(ctx context.Context, wakeID string) (*AgentWake, error)
	// ListPendingAgentWakes returns the agent's unacknowledged wakes that
	// have not expired at now and come after afterSeq, in order.
	ListPendingAgentWakes(ctx context.Context, agentID string, afterSeq int64, now time.Time) ([]*AgentWake, error)
	// EnqueueResourceShare records that k was shared and, if it is the first
	// time and k isn't revoked, stores w like EnqueueAgentWake. w was stored if
	// the record's SharedWakeID is w's.
	EnqueueResourceShare(ctx context.Context, k ResourceShareKey, w *AgentWake) (*ResourceShareRecord, error)
	// RevokeResourceShare records that k was revoked, acknowledges its shared
	// wake if that still waits, and stores w, unless w is nil or an earlier
	// call stored one. w was stored if the record's RevokedWakeID is w's.
	RevokeResourceShare(ctx context.Context, k ResourceShareKey, w *AgentWake) (*ResourceShareRecord, error)
	// PurgeResourceShares deletes the records that no event touched since before.
	PurgeResourceShares(ctx context.Context, before time.Time) (int64, error)
	// ListAgentsWithPendingWakes returns the agents that have unacknowledged
	// wakes which have not expired at now.
	ListAgentsWithPendingWakes(ctx context.Context, now time.Time) ([]string, error)
	// AckAgentWake sets AckedAt to now unless it is set already and returns
	// the wake. It returns ErrNotFound when there is no such wake.
	AckAgentWake(ctx context.Context, wakeID string, now time.Time) (*AgentWake, error)
	// PurgeAgentWakes deletes the wakes that expired at now, and the
	// acknowledged ones acknowledged before ackedBefore.
	PurgeAgentWakes(ctx context.Context, now, ackedBefore time.Time) (int64, error)
}

// AgentSwitch is the on/off state Hive keeps for an agent. Step is queued,
// draining, stopping, resuming, updating, starting or verifying while it
// changes, and on, off or failed once it settled.
type AgentSwitch struct {
	Enabled bool
	Step    string
}

// Settled reports whether the switch is not in the middle of a change.
func (s AgentSwitch) Settled() bool {
	switch s.Step {
	case "", "on", "off", "failed":
		return true
	}
	return false
}

// AgentSwitchReader reads an agent's switch from Hive. It returns nil when
// Hive does not switch agents, and ErrNotFound when it does not know the
// agent.
type AgentSwitchReader interface {
	GetAgentSwitch(ctx context.Context, agentID string) (*AgentSwitch, error)
}
