// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/log"

	"github.com/Work-Fort/Flow/internal/domain"
)

// This file keeps the schedules bound to work items in step with the items:
// template steps with a timed_wake arm a one-shot schedule from a field of
// the item, and schedules bound to an item are cancelled when the item
// leaves their step or reaches a terminal step.

// timedWakeScheduleID is the ID of the schedule the timed_wake of stepID
// arms for itemID. It is the same every time, so arming again updates it.
func timedWakeScheduleID(itemID, stepID string) string {
	sum := sha256.Sum256([]byte("timed_wake\x00" + itemID + "\x00" + stepID))
	return "sch_tw_" + hex.EncodeToString(sum[:])[:12]
}

// isTerminalStep reports whether no transition leaves stepID.
func isTerminalStep(tmpl *domain.WorkflowTemplate, stepID string) bool {
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID == stepID {
			return false
		}
	}
	return true
}

func findStep(tmpl *domain.WorkflowTemplate, stepID string) *domain.Step {
	for i := range tmpl.Steps {
		if tmpl.Steps[i].ID == stepID {
			return &tmpl.Steps[i]
		}
	}
	return nil
}

// timedWakePlan is what the timed_wake of a step wants for an item: a wake at
// At (nil: none) of AgentID.
type timedWakePlan struct {
	step    *domain.Step
	At      *time.Time
	AgentID string
}

// planTimedWake works out the timed wake of stepID for item. It returns nil
// when the step has no timed_wake, and an ErrValidation error when the item's
// field is set but is not a valid time, or names no agent to wake.
func planTimedWake(tmpl *domain.WorkflowTemplate, item *domain.WorkItem, stepID string) (*timedWakePlan, error) {
	step := findStep(tmpl, stepID)
	if step == nil || step.TimedWake == nil {
		return nil, nil
	}
	tw := step.TimedWake
	at, err := tw.ResolveAt(item.Fields)
	if err != nil {
		return nil, fmt.Errorf("step %q timed_wake: %w", step.Key, err)
	}
	if domain.IsSlotRef(tw.AgentID) {
		return &timedWakePlan{step: step}, nil // nobody chose the agent yet, and the assignee isn't it
	}
	p := &timedWakePlan{step: step, At: at, AgentID: firstNonEmpty(tw.AgentID, item.AssignedAgentID)}
	if at != nil && p.AgentID == "" {
		return nil, fmt.Errorf("%w: step %q timed_wake: no agent to wake; set agent_id on the step's timed_wake or assign the work item", domain.ErrValidation, step.Key)
	}
	return p, nil
}

// CheckTimedWake checks that item can be at stepID: when the step has a
// timed_wake, the item's field must be empty or a valid time.
func CheckTimedWake(tmpl *domain.WorkflowTemplate, item *domain.WorkItem, stepID string) error {
	_, err := planTimedWake(tmpl, item, stepID)
	return err
}

// syncItemSchedules brings the schedules bound to item in line with its step
// and fields, after it entered its step (entered) or its fields or assignee
// changed. Failures are logged: the item change itself stands.
func (s *Service) syncItemSchedules(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, entered bool) {
	if err := s.syncItemSchedulesErr(ctx, tmpl, item, entered); err != nil {
		log.Warn("schedules bound to work item not updated", "work_item", item.ID, "err", err)
	}
}

func (s *Service) syncItemSchedulesErr(ctx context.Context, tmpl *domain.WorkflowTemplate, item *domain.WorkItem, entered bool) error {
	terminal := isTerminalStep(tmpl, item.CurrentStepID)
	if entered || terminal {
		bound, err := s.store.ListSchedules(ctx, domain.ScheduleFilter{WorkItemID: item.ID})
		if err != nil {
			return err
		}
		for _, sc := range bound {
			cancel := terminal || (sc.OnlyInStepID != "" && sc.OnlyInStepID != item.CurrentStepID)
			if cancel && sc.Enabled {
				if err := s.disableSchedule(ctx, sc); err != nil {
					return err
				}
			}
		}
	}
	if terminal {
		return nil
	}
	plan, err := planTimedWake(tmpl, item, item.CurrentStepID)
	if err != nil || plan == nil {
		return err
	}
	return s.armTimedWake(ctx, item, plan, entered)
}

func (s *Service) disableSchedule(ctx context.Context, sc *domain.Schedule) error {
	sc.Enabled, sc.NextRunAt = false, nil
	if err := s.store.UpdateSchedule(ctx, sc); err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	return nil
}

// armTimedWake creates or updates the managed schedule of plan. A schedule
// that fired is armed again only when its time changed or the item entered
// the step again; one disabled before it fired is armed again.
func (s *Service) armTimedWake(ctx context.Context, item *domain.WorkItem, plan *timedWakePlan, entered bool) error {
	id := timedWakeScheduleID(item.ID, plan.step.ID)
	existing, err := s.store.GetSchedule(ctx, id)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if plan.At == nil {
		if existing != nil && existing.Enabled {
			return s.disableSchedule(ctx, existing)
		}
		return nil
	}
	prompt := plan.step.TimedWake.Prompt
	if strings.TrimSpace(prompt) == "" {
		prompt = domain.DefaultTimedWakePrompt
	}
	prompt = strings.ReplaceAll(prompt, "{{item.title}}", item.Title)
	onlyIn := ""
	if plan.step.TimedWake.BindsStep() {
		onlyIn = plan.step.ID
	}
	at := *plan.At
	sc := existing
	if sc == nil {
		sc = &domain.Schedule{ID: id, CreatedBy: "flow"}
	}
	// A schedule disabled before it fired (its field was cleared) is armed
	// again even when the field comes back with the same time.
	rearm := existing == nil || entered || sc.RunAt == nil || !sc.RunAt.Equal(at) ||
		(!sc.Enabled && sc.LastFiredAt == nil)
	sc.Name = "timed wake: " + plan.step.Key
	sc.AgentID = plan.AgentID
	sc.InstanceID = item.InstanceID
	if inst, err := s.store.GetInstance(ctx, item.InstanceID); err == nil {
		sc.ProjectID = inst.ProjectID
	} else if !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	sc.CronExpr, sc.Interval, sc.RunAt = "", 0, &at
	sc.Prompt = prompt
	sc.WorkItemID, sc.OnlyInStepID = item.ID, onlyIn
	sc.Labels = map[string]string{domain.ScheduleLabelManaged: domain.ScheduleManagedTimedWake}
	if rearm {
		sc.Enabled, sc.LastFiredAt, sc.NextRunAt = true, nil, &at
	}
	if existing == nil {
		return s.store.CreateSchedule(ctx, sc)
	}
	return s.store.UpdateSchedule(ctx, sc)
}

// firstStep is the template's step with the lowest position.
func firstStep(tmpl *domain.WorkflowTemplate) *domain.Step {
	var first *domain.Step
	for i := range tmpl.Steps {
		if first == nil || tmpl.Steps[i].Position < first.Position {
			first = &tmpl.Steps[i]
		}
	}
	return first
}

// ItemCreated arms the timed wakes of a work item created at its first step
// and fires the item.created rules of its instance.
// It must be called after the item is stored.
func (s *Service) ItemCreated(ctx context.Context, item *domain.WorkItem) {
	inst, tmpl, err := s.itemInstance(ctx, item)
	if err != nil {
		log.Warn("timed wakes of new work item not armed", "work_item", item.ID, "err", err)
		return
	}
	s.syncItemSchedules(ctx, tmpl, item, true)
	s.wakeForNewItem(ctx, tmpl, inst, item, "")
	s.ruleItemCreated(ctx, item)
	s.checkAutoStart(ctx, item.InstanceID)
}

func (s *Service) itemInstance(ctx context.Context, item *domain.WorkItem) (*domain.WorkflowInstance, *domain.WorkflowTemplate, error) {
	inst, err := s.store.GetInstance(ctx, item.InstanceID)
	if err != nil {
		return nil, nil, err
	}
	tmpl, err := s.store.GetTemplate(ctx, inst.TemplateID)
	return inst, tmpl, err
}

func (s *Service) itemTemplate(ctx context.Context, item *domain.WorkItem) (*domain.WorkflowTemplate, error) {
	_, tmpl, err := s.itemInstance(ctx, item)
	return tmpl, err
}

// CheckNewItem checks a work item about to be created at stepID of its
// instance's template (the timed_wake of that step).
func (s *Service) CheckNewItem(ctx context.Context, item *domain.WorkItem) error {
	tmpl, err := s.itemTemplate(ctx, item)
	if err != nil {
		return err
	}
	return CheckTimedWake(tmpl, item, item.CurrentStepID)
}

// CreateScheduledWorkItem creates w, which a schedule's run made, at the
// first step of its instance's template, and arms the step's timed wake. It
// returns ErrAlreadyExists when w.ID is taken (the run made it already). The
// run wakes the schedule's agent, wakes, itself.
func (s *Service) CreateScheduledWorkItem(ctx context.Context, w *domain.WorkItem, wakes string) error {
	inst, tmpl, err := s.itemInstance(ctx, w)
	if err != nil {
		return err
	}
	first := firstStep(tmpl)
	if first == nil {
		return fmt.Errorf("%w: template %q has no steps", domain.ErrValidation, tmpl.ID)
	}
	w.CurrentStepID = first.ID
	if err := CheckTimedWake(tmpl, w, first.ID); err != nil {
		return err
	}
	if err := s.store.CreateWorkItem(ctx, w); err != nil {
		return err
	}
	s.syncItemSchedules(ctx, tmpl, w, true)
	s.wakeForNewItem(ctx, tmpl, inst, w, wakes)
	s.ruleItemCreated(ctx, w)
	s.checkAutoStart(ctx, w.InstanceID)
	return nil
}

// PatchWorkItem patches a work item, refusing fields its step's timed_wake
// cannot read, and re-arms that timed wake when the field or the assignee
// changed.
func (s *Service) PatchWorkItem(ctx context.Context, id string, patch *domain.WorkItemPatch) (*domain.WorkItem, error) {
	timed := patch.Fields != nil || patch.FieldsPatch != nil || patch.AssignedAgentID != nil
	var (
		inst   *domain.WorkflowInstance
		tmpl   *domain.WorkflowTemplate
		before *domain.WorkItem
	)
	if timed {
		var err error
		before, err = s.store.GetWorkItem(ctx, id)
		if err != nil {
			return nil, err
		}
		if inst, tmpl, err = s.itemInstance(ctx, before); err != nil {
			return nil, err
		}
		next := *before
		if patch.Fields != nil {
			next.Fields = patch.Fields
		}
		if patch.FieldsPatch != nil {
			if next.Fields, err = domain.MergeFields(before.Fields, patch.FieldsPatch); err != nil {
				return nil, err
			}
		}
		if patch.AssignedAgentID != nil {
			next.AssignedAgentID = *patch.AssignedAgentID
		}
		if err := CheckTimedWake(tmpl, &next, next.CurrentStepID); err != nil {
			return nil, err
		}
	}
	if patch.Description != nil && before == nil {
		var err error
		if before, err = s.store.GetWorkItem(ctx, id); err != nil {
			return nil, err
		}
	}
	updated, err := s.store.PatchWorkItem(ctx, id, patch)
	if err != nil {
		return nil, err
	}
	if patch.Description != nil || patch.Fields != nil || patch.FieldsPatch != nil {
		if s.contentEdited(ctx, before, id, editorFrom(ctx)) {
			if updated, err = s.store.GetWorkItem(ctx, id); err != nil {
				return nil, err
			}
		}
	}
	if timed {
		s.syncItemSchedules(ctx, tmpl, updated, false)
		if patch.AssignedAgentID != nil && updated.AssignedAgentID != before.AssignedAgentID && !isTerminalStep(tmpl, updated.CurrentStepID) {
			s.wakeAssignee(ctx, inst, updated)
		}
	}
	reassigned := patch.AssignedAgentID != nil && updated.AssignedAgentID != before.AssignedAgentID
	if patch.Placement != nil || reassigned {
		// A new bucket, milestone or rank may make the item ready, and so may
		// the end of its assignment to a person.
		s.checkAutoStart(ctx, updated.InstanceID)
	}
	if reassigned {
		s.sweepUnblocked(context.WithoutCancel(ctx), updated.InstanceID, updated.ID)
	}
	return updated, nil
}

// approvalTargets are the steps an approval of the gate at stepID can
// advance an item to.
func approvalTargets(tmpl *domain.WorkflowTemplate, step *domain.Step) []string {
	var out []string
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID != step.ID || closesWithoutPublishing(tmpl, tr.ID) {
			continue
		}
		if step.Approval != nil && step.Approval.RejectionStepID != "" && tr.ToStepID == step.Approval.RejectionStepID {
			continue
		}
		out = append(out, tr.ToStepID)
	}
	return out
}
