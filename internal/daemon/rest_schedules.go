// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/charmbracelet/log"
	"github.com/danielgtaylor/huma/v2"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// capAgentSchedule also grants managing other agents' schedules and wakes.
const capAgentSchedule = "agent:schedule"

const capInstanceWrite = "instance:write"

// minOwnItemInterval is the shortest interval of a work-item schedule that its
// own agent manages without schedule:write, so that it cannot flood an instance.
const minOwnItemInterval = time.Minute

// DefaultWakeKeepAlive is how often an idle wake stream sends a comment.
const DefaultWakeKeepAlive = 25 * time.Second

// scheduleResponse is a schedule in the snake_case ProtoJSON shape of
// workfort.flow.v1.Schedule, plus who created it and when.
type scheduleResponse struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	AgentID     string            `json:"agent_id"`
	ProjectID   string            `json:"project_id,omitempty"`
	InstanceID  string            `json:"instance_id,omitempty"`
	CronExpr    string            `json:"cron_expr,omitempty" doc:"5-field cron expression in UTC"`
	Interval    string            `json:"interval,omitempty" doc:"Interval as a duration in seconds, e.g. 90s"`
	RunAt       *time.Time        `json:"run_at,omitempty" doc:"Fire time of a one-shot schedule"`
	Prompt      string            `json:"prompt,omitempty"`
	Target      string            `json:"target,omitempty"`
	Enabled     bool              `json:"enabled"`
	NextRunAt   *time.Time        `json:"next_run_at,omitempty"`
	LastFiredAt *time.Time        `json:"last_fired_at,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Payload     map[string]any    `json:"payload,omitempty"`
	Metadata    map[string]any    `json:"metadata,omitempty"`
	// WorkItem is the work item every run creates.
	WorkItem     *domain.ScheduleWorkItem `json:"work_item,omitempty"`
	WorkItemID   string                   `json:"work_item_id,omitempty"`
	OnlyInStepID string                   `json:"only_in_step_id,omitempty"`
	CreatedBy    string                   `json:"created_by,omitempty"`
	CreatedAt    time.Time                `json:"created_at"`
	UpdatedAt    time.Time                `json:"updated_at"`
}

// formatInterval writes d like a ProtoJSON Duration ("90s", "1.5s").
func formatInterval(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return fmt.Sprintf("%gs", d.Seconds())
}

func objectOf(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

func scheduleToResponse(s *domain.Schedule) scheduleResponse {
	return scheduleResponse{
		ID: s.ID, Name: s.Name, AgentID: s.AgentID, ProjectID: s.ProjectID, InstanceID: s.InstanceID,
		CronExpr: s.CronExpr, Interval: formatInterval(s.Interval), RunAt: s.RunAt, Prompt: s.Prompt, Target: s.Target,
		Enabled: s.Enabled, NextRunAt: s.NextRunAt, LastFiredAt: s.LastFiredAt, Labels: s.Labels,
		Payload: objectOf(s.Payload), Metadata: objectOf(s.Metadata),
		WorkItem: s.WorkItem, WorkItemID: s.WorkItemID, OnlyInStepID: s.OnlyInStepID,
		CreatedBy: s.CreatedBy, CreatedAt: s.CreatedAt.UTC(), UpdatedAt: s.UpdatedAt.UTC(),
	}
}

// scheduleBody is the body of a create or update. On update, fields left out
// keep their value; an empty labels, payload or metadata object clears it.
// Setting any of cron_expr, interval and run_at replaces the schedule's
// timing with the ones given.
type scheduleBody struct {
	Name       *string           `json:"name,omitempty"`
	AgentID    *string           `json:"agent_id,omitempty" doc:"Canonical Hive agent ID to wake; default: the caller"`
	ProjectID  *string           `json:"project_id,omitempty"`
	InstanceID *string           `json:"instance_id,omitempty"`
	CronExpr   *string           `json:"cron_expr,omitempty" doc:"5-field cron expression in UTC"`
	Interval   *string           `json:"interval,omitempty" doc:"Interval such as 90s, 15m or 1h (at least 1s)"`
	RunAt      *time.Time        `json:"run_at,omitempty" doc:"Fire once at this time (RFC 3339)"`
	Prompt     *string           `json:"prompt,omitempty" doc:"Text of the turn the wake starts"`
	Target     *string           `json:"target,omitempty" doc:"Delivery target; an http(s) URL also receives a signed schedule.fired Standard Webhook"`
	Enabled    *bool             `json:"enabled,omitempty" doc:"Default true"`
	Labels     map[string]string `json:"labels,omitempty"`
	Payload    map[string]any    `json:"payload,omitempty" doc:"Delivered with every firing (as the wake's context)"`
	Metadata   map[string]any    `json:"metadata,omitempty"`
	// WorkItem makes every run create a work item before waking the agent.
	WorkItem      *domain.ScheduleWorkItem `json:"work_item,omitempty" doc:"Create (and log) a work item on every run, before the agent is woken. Title and description may use {{schedule.name}}, {{date}}, {{time}} and {{fired_at}} (UTC). Needs work_item:write on the target instance's project"`
	ClearWorkItem bool                     `json:"clear_work_item,omitempty" doc:"Stop creating work items (update only)"`
	WorkItemID    *string                  `json:"work_item_id,omitempty" doc:"Bind the schedule to this work item: it is cancelled when the item reaches a terminal step; empty unbinds"`
	OnlyInStepID  *string                  `json:"only_in_step_id,omitempty" doc:"With work_item_id: only while the item is at this step; cancelled when it leaves"`
}

func rawObject(m map[string]any) (json.RawMessage, error) {
	if len(m) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(m)
	return b, err
}

// apply writes the given fields onto s.
func (b *scheduleBody) apply(s *domain.Schedule) error {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = strings.TrimSpace(*v)
		}
	}
	set(&s.Name, b.Name)
	set(&s.AgentID, b.AgentID)
	set(&s.ProjectID, b.ProjectID)
	set(&s.InstanceID, b.InstanceID)
	set(&s.Target, b.Target)
	if b.Prompt != nil {
		s.Prompt = *b.Prompt
	}
	if b.Enabled != nil {
		s.Enabled = *b.Enabled
	}
	if b.CronExpr != nil || b.Interval != nil || b.RunAt != nil {
		s.CronExpr, s.Interval, s.RunAt = "", 0, nil
		set(&s.CronExpr, b.CronExpr)
		if b.Interval != nil && strings.TrimSpace(*b.Interval) != "" {
			d, err := time.ParseDuration(strings.TrimSpace(*b.Interval))
			if err != nil {
				return fmt.Errorf("%w: interval: %v", domain.ErrValidation, err)
			}
			s.Interval = d
		}
		if b.RunAt != nil && !b.RunAt.IsZero() {
			t := domain.NormalizeTimestamp(*b.RunAt)
			s.RunAt = &t
		}
	}
	if b.ClearWorkItem {
		s.WorkItem = nil
	}
	if b.WorkItem != nil {
		wi := *b.WorkItem
		// Trimmed before canWrite, which must see the instance that is stored.
		wi.InstanceID = strings.TrimSpace(wi.InstanceID)
		s.WorkItem = &wi
	}
	set(&s.WorkItemID, b.WorkItemID)
	set(&s.OnlyInStepID, b.OnlyInStepID)
	if b.Labels != nil {
		s.Labels = b.Labels
		if len(s.Labels) == 0 {
			s.Labels = nil
		}
	}
	var err error
	if b.Payload != nil {
		if s.Payload, err = rawObject(b.Payload); err != nil {
			return fmt.Errorf("%w: payload: %v", domain.ErrValidation, err)
		}
	}
	if b.Metadata != nil {
		if s.Metadata, err = rawObject(b.Metadata); err != nil {
			return fmt.Errorf("%w: metadata: %v", domain.ErrValidation, err)
		}
	}
	return nil
}

type (
	scheduleCreateInput struct{ Body scheduleBody }
	scheduleUpdateInput struct {
		ID   string `path:"id"`
		Body scheduleBody
	}
	scheduleIDInput struct {
		ID string `path:"id"`
	}
	scheduleListInput struct {
		AgentID    string `query:"agent_id"`
		ProjectID  string `query:"project_id"`
		InstanceID string `query:"instance_id"`
		Name       string `query:"name"`
		WorkItemID string `query:"work_item_id" doc:"Only the schedules bound to this work item"`
		Enabled    string `query:"enabled" enum:"true,false," doc:"true or false; empty lists both"`
	}
	scheduleOutput     struct{ Body scheduleResponse }
	scheduleListOutput struct {
		Body struct {
			Schedules []scheduleResponse `json:"schedules"`
		}
	}
	wakeAckInput struct {
		WakeID string `path:"wake_id"`
	}
	wakeCreateInput struct {
		Body struct {
			AgentID string            `json:"agent_id,omitempty" doc:"Agent to wake; default: the caller"`
			Name    string            `json:"name,omitempty"`
			Reason  string            `json:"reason,omitempty" doc:"manual (default), mention or another reason. Mention wakes carry no prompt"`
			Prompt  string            `json:"prompt,omitempty"`
			Labels  map[string]string `json:"labels,omitempty"`
			Context map[string]any    `json:"context,omitempty"`
		}
	}
	wakeResponse struct {
		WakeID     string            `json:"wake_id"`
		AgentID    string            `json:"agent_id"`
		ScheduleID string            `json:"schedule_id,omitempty"`
		Name       string            `json:"name,omitempty"`
		Reason     string            `json:"reason"`
		Prompt     string            `json:"prompt,omitempty"`
		FiredAt    time.Time         `json:"fired_at"`
		Labels     map[string]string `json:"labels,omitempty"`
		Context    map[string]any    `json:"context,omitempty"`
		AckedAt    *time.Time        `json:"acked_at,omitempty"`
		ExpiresAt  time.Time         `json:"expires_at"`
	}
	wakeOutput struct{ Body wakeResponse }
)

func wakeToResponse(w *domain.AgentWake) wakeResponse {
	return wakeResponse{
		WakeID: w.WakeID, AgentID: w.AgentID, ScheduleID: w.ScheduleID, Name: w.Name, Reason: w.Reason, Prompt: w.Prompt,
		FiredAt: w.FiredAt.UTC(), Labels: w.Labels, Context: objectOf(w.Context), AckedAt: w.AckedAt, ExpiresAt: w.ExpiresAt.UTC(),
	}
}

// scheduleAPI serves the schedules and agent wakes.
type scheduleAPI struct {
	svc       *schedules.Service
	authz     *AuthzService
	keepAlive time.Duration
}

// isSelf reports whether agentID is the authenticated caller.
func isSelf(ctx context.Context, agentID string) bool {
	id, ok := flowauth.IdentityFromContext(ctx)
	return ok && agentID != "" && (agentID == id.CanonicalName() || agentID == id.Subject)
}

// callerName is the canonical name of the authenticated caller, or "".
func callerName(ctx context.Context) string {
	if id, ok := flowauth.IdentityFromContext(ctx); ok {
		return id.CanonicalName()
	}
	return ""
}

// scheduleProject is the project a schedule belongs to, for policy checks.
func (a *scheduleAPI) scheduleProject(ctx context.Context, s *domain.Schedule) policy.ProjectRef {
	if s.ProjectID != "" {
		ref := a.authz.ResolveProject(ctx, s.ProjectID)
		if ref.ID == "" && ref.Name == "" {
			// Unknown project: still only rules for "*" or this ID match.
			ref.ID = s.ProjectID
		}
		return ref
	}
	if s.InstanceID == "" && (s.WorkItem != nil || s.WorkItemID != "") {
		// Only the work item target names a project.
		return a.itemTarget(ctx, s)
	}
	return a.authz.ResolveInstanceProject(ctx, s.InstanceID)
}

// itemTarget is the project of the work items a schedule creates or is bound
// to.
func (a *scheduleAPI) itemTarget(ctx context.Context, s *domain.Schedule) policy.ProjectRef {
	if s.WorkItemID != "" {
		return a.authz.ResolveWorkItemProject(ctx, s.WorkItemID)
	}
	return a.authz.ResolveInstanceProject(ctx, schedules.EffectiveInstanceID(s))
}

// allowedOther checks capability (or agent:schedule) on target, for acting on
// other agents' schedules and wakes.
func (a *scheduleAPI) allowedOther(ctx context.Context, capability string, target policy.ProjectRef) error {
	err := a.authz.Authorize(ctx, capability, target)
	if err == nil || !errors.Is(err, domain.ErrPermissionDenied) {
		return err
	}
	if a.authz.Authorize(ctx, capAgentSchedule, target) == nil {
		return nil
	}
	return err
}

// canWake decides whether the caller may wake agentID: itself always, others
// with agent:wake, or with schedule:write or agent:schedule. Agents belong to no
// project, so only rules for all projects count.
func (a *scheduleAPI) canWake(ctx context.Context, agentID string) error {
	if !a.authz.PolicyActive() || isSelf(ctx, agentID) {
		return nil
	}
	err := a.authz.Authorize(ctx, policy.CapAgentWake, policy.ProjectRef{})
	if errors.Is(err, domain.ErrPermissionDenied) && a.allowedOther(ctx, policy.CapScheduleWrite, policy.ProjectRef{}) == nil {
		return nil
	}
	return err
}

// canRead decides whether the caller may see s: its own agent's schedules
// always, others' with schedule:read on the schedule's project.
func (a *scheduleAPI) canRead(ctx context.Context, s *domain.Schedule) error {
	if !a.authz.PolicyActive() || isSelf(ctx, s.AgentID) {
		return nil
	}
	return a.allowedOther(ctx, policy.CapScheduleRead, a.scheduleProject(ctx, s))
}

// canWrite decides whether the caller may store s. Callers manage their own
// schedules without a capability as long as these name no project or
// instance and send no webhooks; anything else takes schedule:write on the
// schedule's project.
//
// Schedules that create work items, or are bound to one, take both
// schedule:write and work_item:write on the project of the target instance
// (or of the bound item), plus schedule:write on the schedule's own project
// when it names one. A caller without these may still manage its own schedules
// that create work items: see canWriteOwnItems.
func (a *scheduleAPI) canWrite(ctx context.Context, s *domain.Schedule) error {
	_, err := a.writeAccess(ctx, s)
	return err
}

// writeAccess is canWrite. ownItems reports that only canWriteOwnItems let the
// caller through.
func (a *scheduleAPI) writeAccess(ctx context.Context, s *domain.Schedule) (ownItems bool, err error) {
	if !a.authz.PolicyActive() {
		return false, nil
	}
	if s.WorkItem != nil || s.WorkItemID != "" {
		err := a.canWriteItems(ctx, s)
		if !errors.Is(err, domain.ErrPermissionDenied) || s.WorkItem == nil || s.WorkItemID != "" || !isSelf(ctx, s.AgentID) {
			return false, err
		}
		return true, a.canWriteOwnItems(ctx, s)
	}
	if isSelf(ctx, s.AgentID) && s.ProjectID == "" && s.InstanceID == "" && !schedules.IsWebhookTarget(s.Target) {
		return false, nil
	}
	return false, a.allowedOther(ctx, policy.CapScheduleWrite, a.scheduleProject(ctx, s))
}

// prepareWrite checks that the caller may store s. Without schedule:write, the
// items of s get the requester that they would get if the caller created them
// directly, so that nobody approves their own item at a gate that refuses it.
func (a *scheduleAPI) prepareWrite(ctx context.Context, s *domain.Schedule) error {
	ownItems, err := a.writeAccess(ctx, s)
	if err != nil || !ownItems {
		return err
	}
	inst, err := a.authz.store.GetInstance(ctx, schedules.EffectiveInstanceID(s))
	if errors.Is(err, domain.ErrNotFound) {
		return nil // refused by the schedule's validation
	}
	if err != nil {
		return err
	}
	tmpl, err := a.authz.store.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(s.WorkItem.Fields)
	if err != nil {
		return fmt.Errorf("%w: work_item.fields: %v", domain.ErrValidation, err)
	}
	wi := *s.WorkItem
	wi.Fields = objectOf(enrichRequesterField(ctx, inst, tmpl, raw))
	s.WorkItem = &wi
	return nil
}

// canWriteItems is canWrite with schedule:write, for schedules that create
// work items or are bound to one.
func (a *scheduleAPI) canWriteItems(ctx context.Context, s *domain.Schedule) error {
	target := a.itemTarget(ctx, s)
	if err := a.allowedOther(ctx, policy.CapScheduleWrite, target); err != nil {
		return err
	}
	if err := a.authz.Authorize(ctx, policy.CapWorkItemWrite, target); err != nil {
		return err
	}
	if s.ProjectID == "" && s.InstanceID == "" {
		return nil
	}
	// The schedule's own project too, so work_item.instance_id cannot
	// carry a schedule into a project the caller may not schedule in.
	return a.allowedOther(ctx, policy.CapScheduleWrite, a.scheduleProject(ctx, s))
}

// canWriteOwnItems is canWrite without schedule:write, for a schedule of the
// caller that creates work items. It takes work_item:write on the project of
// the target instance, and instance:write there and on every project that the
// schedule names. Webhook targets, protected instances (without
// policy:super_admin) and intervals under minOwnItemInterval are refused.
func (a *scheduleAPI) canWriteOwnItems(ctx context.Context, s *domain.Schedule) error {
	if schedules.IsWebhookTarget(s.Target) {
		return fmt.Errorf("%w: a schedule with a webhook target requires %s", domain.ErrPermissionDenied, policy.CapScheduleWrite)
	}
	if s.Interval != 0 && s.Interval < minOwnItemInterval {
		return fmt.Errorf("%w: a schedule that creates work items more often than every %s requires %s",
			domain.ErrPermissionDenied, minOwnItemInterval, policy.CapScheduleWrite)
	}
	target := a.itemTarget(ctx, s)
	if err := a.authz.Authorize(ctx, policy.CapWorkItemWrite, target); err != nil {
		return err
	}
	if err := a.authz.Authorize(ctx, capInstanceWrite, target); err != nil {
		return err
	}
	if s.ProjectID != "" {
		if err := a.authz.Authorize(ctx, capInstanceWrite, a.scheduleProject(ctx, s)); err != nil {
			return err
		}
	}
	if s.InstanceID != "" {
		if err := a.authz.Authorize(ctx, capInstanceWrite, a.authz.ResolveInstanceProject(ctx, s.InstanceID)); err != nil {
			return err
		}
	}
	for _, id := range []string{schedules.EffectiveInstanceID(s), s.InstanceID} {
		if err := a.guardProtectedInstance(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// guardProtectedInstance refuses a protected instance to callers without
// policy:super_admin. A missing instance is left to the schedule's validation.
func (a *scheduleAPI) guardProtectedInstance(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	inst, err := a.authz.store.GetInstance(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !inst.Protected {
		return nil
	}
	err = a.authz.Authorize(ctx, policy.CapPolicySuperAdmin, policy.ProjectRef{})
	if errors.Is(err, domain.ErrPermissionDenied) {
		return fmt.Errorf("%w: instance %q is protected; scheduling work items for it requires %s or %s",
			domain.ErrPermissionDenied, id, policy.CapScheduleWrite, policy.CapPolicySuperAdmin)
	}
	return err
}

// externalScheduleRefused answers an outside caller who creates or changes a
// schedule, or creates a wake.
const externalScheduleRefused = "outside accounts can't create or change schedules or wake agents"

// refuseExternal refuses callers of an additional OIDC issuer, whatever the
// policy grants them.
func refuseExternal(ctx context.Context) error {
	if externalCaller(ctx) {
		return huma.NewError(http.StatusForbidden, externalScheduleRefused)
	}
	return nil
}

func humaAuthzErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, domain.ErrPermissionDenied) {
		return huma.NewError(http.StatusForbidden, err.Error())
	}
	return mapDomainErr(err)
}

func (a *scheduleAPI) load(ctx context.Context, id string) (*domain.Schedule, error) {
	s, err := a.svc.Store().GetSchedule(ctx, id)
	if err != nil {
		return nil, mapDomainErr(err)
	}
	if err := a.canRead(ctx, s); err != nil {
		// Do not tell others' schedules apart from missing ones.
		if errors.Is(err, domain.ErrPermissionDenied) {
			return nil, huma.NewError(http.StatusNotFound, fmt.Sprintf("schedule %q not found", id))
		}
		return nil, mapDomainErr(err)
	}
	return s, nil
}

func registerScheduleRoutes(api huma.API, mux *http.ServeMux, svc *schedules.Service, authz *AuthzService, keepAlive time.Duration) {
	if keepAlive <= 0 {
		keepAlive = DefaultWakeKeepAlive
	}
	a := &scheduleAPI{svc: svc, authz: authz, keepAlive: keepAlive}
	tags := []string{"Schedules"}

	huma.Register(api, huma.Operation{
		OperationID: "create-schedule", Method: http.MethodPost, Path: "/v1/schedules",
		Summary: "Create a schedule", DefaultStatus: http.StatusCreated, Tags: tags,
	}, func(ctx context.Context, in *scheduleCreateInput) (*scheduleOutput, error) {
		if err := refuseExternal(ctx); err != nil {
			return nil, err
		}
		s := &domain.Schedule{Enabled: true, CreatedBy: callerName(ctx)}
		if err := in.Body.apply(s); err != nil {
			return nil, mapDomainErr(err)
		}
		if s.AgentID == "" && !schedules.IsWebhookTarget(s.Target) {
			s.AgentID = callerName(ctx)
		}
		if err := a.prepareWrite(ctx, s); err != nil {
			return nil, humaAuthzErr(err)
		}
		if err := a.svc.Create(ctx, s); err != nil {
			return nil, mapDomainErr(err)
		}
		return &scheduleOutput{Body: scheduleToResponse(s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "list-schedules", Method: http.MethodGet, Path: "/v1/schedules",
		Summary: "List the schedules the caller may see", Tags: tags,
	}, func(ctx context.Context, in *scheduleListInput) (*scheduleListOutput, error) {
		f := domain.ScheduleFilter{AgentID: in.AgentID, ProjectID: in.ProjectID, InstanceID: in.InstanceID, Name: in.Name, WorkItemID: in.WorkItemID}
		if in.Enabled != "" {
			v := in.Enabled == "true"
			f.Enabled = &v
		}
		list, err := a.svc.Store().ListSchedules(ctx, f)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		out := &scheduleListOutput{}
		out.Body.Schedules = []scheduleResponse{}
		for _, s := range list {
			if err := a.canRead(ctx, s); err != nil {
				if errors.Is(err, domain.ErrPermissionDenied) {
					continue
				}
				return nil, mapDomainErr(err)
			}
			out.Body.Schedules = append(out.Body.Schedules, scheduleToResponse(s))
		}
		return out, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "get-schedule", Method: http.MethodGet, Path: "/v1/schedules/{id}",
		Summary: "Get a schedule", Tags: tags,
	}, func(ctx context.Context, in *scheduleIDInput) (*scheduleOutput, error) {
		s, err := a.load(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		return &scheduleOutput{Body: scheduleToResponse(s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "update-schedule", Method: http.MethodPatch, Path: "/v1/schedules/{id}",
		Summary: "Change a schedule; its next run is worked out again", Tags: tags,
	}, func(ctx context.Context, in *scheduleUpdateInput) (*scheduleOutput, error) {
		if err := refuseExternal(ctx); err != nil {
			return nil, err
		}
		before, err := a.load(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if err := a.canWrite(ctx, before); err != nil {
			return nil, humaAuthzErr(err)
		}
		s := *before
		if err := in.Body.apply(&s); err != nil {
			return nil, mapDomainErr(err)
		}
		if err := a.prepareWrite(ctx, &s); err != nil {
			return nil, humaAuthzErr(err)
		}
		if err := a.svc.Update(ctx, before, &s); err != nil {
			return nil, mapDomainErr(err)
		}
		return &scheduleOutput{Body: scheduleToResponse(&s)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "delete-schedule", Method: http.MethodDelete, Path: "/v1/schedules/{id}",
		Summary: "Delete a schedule", DefaultStatus: http.StatusNoContent, Tags: tags,
	}, func(ctx context.Context, in *scheduleIDInput) (*struct{}, error) {
		s, err := a.load(ctx, in.ID)
		if err != nil {
			return nil, err
		}
		if err := a.canWrite(ctx, s); err != nil {
			return nil, humaAuthzErr(err)
		}
		if err := a.svc.Store().DeleteSchedule(ctx, s.ID); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "create-wake", Method: http.MethodPost, Path: "/v1/wakes",
		Summary: "Wake an agent now", DefaultStatus: http.StatusCreated, Tags: tags,
	}, func(ctx context.Context, in *wakeCreateInput) (*wakeOutput, error) {
		if err := refuseExternal(ctx); err != nil {
			return nil, err
		}
		agentID := strings.TrimSpace(in.Body.AgentID)
		if agentID == "" {
			agentID = callerName(ctx)
		}
		if err := a.canWake(ctx, agentID); err != nil {
			return nil, humaAuthzErr(err)
		}
		st, err := structpb.NewStruct(in.Body.Context)
		if err != nil {
			return nil, huma.NewError(http.StatusBadRequest, "context: "+err.Error())
		}
		if len(in.Body.Context) == 0 {
			st = nil
		}
		w, err := a.svc.EnqueueWake(ctx, &flowv1.AgentWake{
			AgentId: agentID, Name: in.Body.Name, Reason: in.Body.Reason, Prompt: in.Body.Prompt,
			Labels: in.Body.Labels, Context: st, FiredAt: timestamppb.Now(),
		})
		if err != nil {
			return nil, mapDomainErr(err)
		}
		return &wakeOutput{Body: wakeToResponse(w)}, nil
	})

	huma.Register(api, huma.Operation{
		OperationID: "ack-wake", Method: http.MethodPost, Path: "/v1/wakes/{wake_id}/ack",
		Summary: "Acknowledge a wake (idempotent)", DefaultStatus: http.StatusNoContent, Tags: tags,
	}, func(ctx context.Context, in *wakeAckInput) (*struct{}, error) {
		w, err := a.svc.Store().GetAgentWake(ctx, in.WakeID)
		if err != nil {
			return nil, mapDomainErr(err)
		}
		if a.authz.PolicyActive() && !isSelf(ctx, w.AgentID) {
			if err := a.allowedOther(ctx, policy.CapScheduleWrite, policy.ProjectRef{}); err != nil {
				return nil, humaAuthzErr(err)
			}
		}
		if _, err := a.svc.Store().AckAgentWake(ctx, w.WakeID, time.Now()); err != nil {
			return nil, mapDomainErr(err)
		}
		return nil, nil
	})

	mux.HandleFunc("GET /v1/agents/me/wakes/stream", a.stream)
	mux.HandleFunc("GET /v1/agents/{agent_id}/wakes/stream", a.stream)
	mux.HandleFunc("GET /v1/wakes/stream", a.stream)
}

// stream sends the agent's wakes as server-sent events: first the pending
// ones after Last-Event-ID (all pending ones without it), then new ones as
// they come.
func (a *scheduleAPI) stream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var agentID string
	switch {
	case r.URL.Path == "/v1/agents/me/wakes/stream":
		agentID = callerName(ctx)
	case r.PathValue("agent_id") != "":
		agentID = r.PathValue("agent_id")
	default: // /v1/wakes/stream
		if agentID = r.URL.Query().Get("agent_id"); agentID == "" {
			agentID = callerName(ctx)
		}
	}
	if agentID == "" {
		http.Error(w, `{"error":"no agent: authenticate, or name the agent with agent_id"}`, http.StatusBadRequest)
		return
	}
	if a.authz.PolicyActive() && !isSelf(ctx, agentID) {
		if err := a.allowedOther(ctx, policy.CapScheduleRead, policy.ProjectRef{}); err != nil {
			status := http.StatusForbidden
			if !errors.Is(err, domain.ErrPermissionDenied) {
				status = http.StatusInternalServerError
			}
			http.Error(w, `{"error":"forbidden"}`, status)
			return
		}
	}
	store := a.svc.Store()
	var after int64
	last := r.Header.Get("Last-Event-ID")
	if last == "" {
		last = r.URL.Query().Get("last_event_id")
	}
	if last != "" {
		// An unknown ID (purged, or another agent's) replays every pending wake.
		if lw, err := store.GetAgentWake(ctx, last); err == nil && lw.AgentID == agentID {
			after = lw.Seq
		}
	}

	rc := http.NewResponseController(w)
	// The stream outlives the server's read and write timeouts.
	_ = rc.SetReadDeadline(time.Time{})
	_ = rc.SetWriteDeadline(time.Time{})
	signal, unsubscribe := a.svc.Hub().Subscribe(agentID)
	defer unsubscribe()

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprint(w, ": connected\n\n"); err != nil {
		return
	}
	_ = rc.Flush()

	send := func() error {
		wakes, err := a.svc.PendingWakes(ctx, agentID, after, time.Now())
		if err != nil {
			return err
		}
		for _, wk := range wakes {
			data, err := schedules.WakeFrame(wk)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", wk.WakeID, schedules.EventAgentWake, data); err != nil {
				return err
			}
			after = wk.Seq
		}
		return rc.Flush()
	}
	if err := send(); err != nil {
		log.Debug("wake stream ended", "agent", agentID, "err", err)
		return
	}
	keepAlive := time.NewTicker(a.keepAlive)
	defer keepAlive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.svc.Hub().Done():
			return
		case <-signal:
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
		}
		// Also on keepalives, for wakes another Flow replica queued.
		if err := send(); err != nil {
			log.Debug("wake stream ended", "agent", agentID, "err", err)
			return
		}
	}
}

// scheduleWorkItems gives the scheduler the work items: reads from the store,
// creation through the workflow engine (which arms the item's timed wakes).
type scheduleWorkItems struct {
	domain.Store
	svc *workflow.Service
}

func (w scheduleWorkItems) CreateScheduledWorkItem(ctx context.Context, item *domain.WorkItem, wakes string) error {
	return w.svc.CreateScheduledWorkItem(ctx, item, wakes)
}
