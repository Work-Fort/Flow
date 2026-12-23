// SPDX-License-Identifier: Apache-2.0
package schedules

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// WorkItems is what schedules that create work items, or are bound to one,
// need of Flow's workflow engine.
type WorkItems interface {
	GetInstance(ctx context.Context, id string) (*domain.WorkflowInstance, error)
	GetTemplate(ctx context.Context, id string) (*domain.WorkflowTemplate, error)
	GetWorkItem(ctx context.Context, id string) (*domain.WorkItem, error)
	ListWorkItems(ctx context.Context, instanceID, stepID, agentID string, priority domain.Priority) ([]*domain.WorkItem, error)
	// CreateScheduledWorkItem creates w at the first step of its instance's
	// template. It returns ErrAlreadyExists when w.ID is taken. wakes is the
	// agent the run wakes itself, if any.
	CreateScheduledWorkItem(ctx context.Context, w *domain.WorkItem, wakes string) error
}

// FiredRun is a run of a schedule that fired, as told to OnFired hooks.
type FiredRun struct {
	Schedule *domain.Schedule
	// DueAt is when the run was due; FiredAt when it fired.
	DueAt   time.Time
	FiredAt time.Time
	// InstanceID and WorkItem are the workflow instance and the work item
	// the run is for (created by it, or the one the schedule is bound to),
	// if any.
	InstanceID string
	WorkItem   *domain.WorkItem
	// Wake is the wake the run queued, if any.
	Wake *domain.AgentWake
}

// OnFired registers fn to be called after every run that fired, in the
// scheduler loop. fn must not block for long.
func (s *Service) OnFired(fn func(context.Context, FiredRun)) {
	s.hooksMu.Lock()
	defer s.hooksMu.Unlock()
	s.onFired = append(s.onFired, fn)
}

func (s *Service) runFiredHooks(ctx context.Context, run FiredRun) {
	s.hooksMu.Lock()
	hooks := slices.Clone(s.onFired)
	s.hooksMu.Unlock()
	for _, fn := range hooks {
		fn(ctx, run)
	}
}

var validPriorities = map[string]bool{
	string(domain.PriorityCritical): true, string(domain.PriorityHigh): true,
	string(domain.PriorityNormal): true, string(domain.PriorityLow): true,
}

// usable reports why inst cannot take new work, or "".
func usable(inst *domain.WorkflowInstance) string {
	switch inst.Status {
	case domain.InstanceStatusArchived, domain.InstanceStatusCompleted:
		return fmt.Sprintf("workflow instance %q is %s", inst.ID, inst.Status)
	}
	return ""
}

// checkWorkItems validates the work item settings of sc.
func (s *Service) checkWorkItems(ctx context.Context, sc *domain.Schedule) error {
	sc.WorkItemID = strings.TrimSpace(sc.WorkItemID)
	sc.OnlyInStepID = strings.TrimSpace(sc.OnlyInStepID)
	if sc.WorkItem == nil && sc.WorkItemID == "" {
		if sc.OnlyInStepID != "" {
			return fmt.Errorf("%w: only_in_step_id needs work_item_id", domain.ErrValidation)
		}
		return nil
	}
	if sc.WorkItem != nil && sc.WorkItemID != "" {
		return fmt.Errorf("%w: work_item (create an item per run) and work_item_id (bind to an item) are mutually exclusive", domain.ErrValidation)
	}
	if s.cfg.Items == nil {
		return fmt.Errorf("%w: this Flow cannot tie schedules to work items", domain.ErrValidation)
	}
	if sc.WorkItem != nil {
		wi := sc.WorkItem
		wi.InstanceID, wi.Title = strings.TrimSpace(wi.InstanceID), strings.TrimSpace(wi.Title)
		wi.Priority, wi.AssignedTo = strings.TrimSpace(wi.Priority), strings.TrimSpace(wi.AssignedTo)
		if wi.Title == "" {
			return fmt.Errorf("%w: work_item.title is required", domain.ErrValidation)
		}
		if wi.Priority != "" && !validPriorities[wi.Priority] {
			return fmt.Errorf("%w: work_item.priority must be critical, high, normal or low", domain.ErrValidation)
		}
		instID := EffectiveInstanceID(sc)
		if instID == "" {
			return fmt.Errorf("%w: work_item needs a target instance: set work_item.instance_id or instance_id", domain.ErrValidation)
		}
		inst, err := s.cfg.Items.GetInstance(ctx, instID)
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: work_item target instance %q does not exist", domain.ErrValidation, instID)
		}
		if err != nil {
			return err
		}
		if why := usable(inst); why != "" {
			return fmt.Errorf("%w: %s", domain.ErrValidation, why)
		}
		if _, err := json.Marshal(wi.Fields); err != nil {
			return fmt.Errorf("%w: work_item.fields: %v", domain.ErrValidation, err)
		}
		return nil
	}
	item, err := s.cfg.Items.GetWorkItem(ctx, sc.WorkItemID)
	if errors.Is(err, domain.ErrNotFound) {
		return fmt.Errorf("%w: work item %q does not exist", domain.ErrValidation, sc.WorkItemID)
	}
	if err != nil {
		return err
	}
	if sc.InstanceID == "" {
		sc.InstanceID = item.InstanceID
	} else if sc.InstanceID != item.InstanceID {
		return fmt.Errorf("%w: work item %q is in instance %q, not %q", domain.ErrValidation, item.ID, item.InstanceID, sc.InstanceID)
	}
	if sc.OnlyInStepID != "" {
		inst, err := s.cfg.Items.GetInstance(ctx, item.InstanceID)
		if err != nil {
			return err
		}
		tmpl, err := s.cfg.Items.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return err
		}
		found := false
		for _, st := range tmpl.Steps {
			if st.ID == sc.OnlyInStepID {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("%w: only_in_step_id %q is not a step of the work item's template", domain.ErrValidation, sc.OnlyInStepID)
		}
	}
	return nil
}

// EffectiveInstanceID is the instance the work items of sc are created in:
// work_item.instance_id, else the schedule's instance_id.
func EffectiveInstanceID(sc *domain.Schedule) string {
	if sc.WorkItem != nil && sc.WorkItem.InstanceID != "" {
		return sc.WorkItem.InstanceID
	}
	return sc.InstanceID
}

// scheduledItemID is the ID of the work item the run of sc due at dueAt
// creates: the same for every attempt, so that a run creates one item.
func scheduledItemID(scheduleID string, dueAt time.Time) string {
	sum := sha256.Sum256([]byte(scheduleID + "\x00" + dueAt.UTC().Format(time.RFC3339Nano)))
	return "wi_" + hex.EncodeToString(sum[:])[:8]
}

// expand fills in the template variables of a scheduled item's text.
func expand(text string, sc *domain.Schedule, firedAt time.Time) string {
	firedAt = firedAt.UTC()
	return strings.NewReplacer(
		"{{schedule.name}}", sc.Name,
		"{{date}}", firedAt.Format(time.DateOnly),
		"{{time}}", firedAt.Format("15:04"),
		"{{fired_at}}", firedAt.Format(time.RFC3339),
	).Replace(text)
}

// isTerminal reports whether no transition leaves stepID.
func isTerminal(tmpl *domain.WorkflowTemplate, stepID string) bool {
	for _, tr := range tmpl.Transitions {
		if tr.FromStepID == stepID {
			return false
		}
	}
	return true
}

// itemRun is what a run of a schedule tied to work items found before it is
// claimed.
type itemRun struct {
	// skip is why the run does not fire: suppressed, or failed (the
	// target instance is gone).
	skip   string
	failed bool
	// cancel disables the schedule: its bound item is gone or left the step.
	cancel     bool
	instanceID string
	item       *domain.WorkItem
}

// prepareItemRun checks a due run of sc against its work items. An error is
// a lookup that failed; the run is tried again on the next tick.
func (s *Service) prepareItemRun(ctx context.Context, sc *domain.Schedule) (itemRun, error) {
	var run itemRun
	if s.cfg.Items == nil {
		if sc.WorkItem != nil || sc.WorkItemID != "" {
			return itemRun{skip: "this Flow cannot tie schedules to work items", failed: true}, nil
		}
		return run, nil
	}
	switch {
	case sc.WorkItemID != "":
		run.instanceID = sc.InstanceID
		item, err := s.cfg.Items.GetWorkItem(ctx, sc.WorkItemID)
		if errors.Is(err, domain.ErrNotFound) {
			return itemRun{skip: "work item " + sc.WorkItemID + " no longer exists", cancel: true, instanceID: sc.InstanceID}, nil
		}
		if err != nil {
			return run, err
		}
		run.item, run.instanceID = item, item.InstanceID
		if sc.OnlyInStepID != "" && item.CurrentStepID != sc.OnlyInStepID {
			run.skip, run.cancel = "work item "+item.ID+" is no longer at step "+sc.OnlyInStepID, true
			return run, nil
		}
		inst, err := s.cfg.Items.GetInstance(ctx, item.InstanceID)
		if err != nil {
			return run, err
		}
		tmpl, err := s.cfg.Items.GetTemplate(ctx, inst.TemplateID)
		if err != nil {
			return run, err
		}
		if isTerminal(tmpl, item.CurrentStepID) {
			run.skip, run.cancel = "work item "+item.ID+" is closed", true
		}
	case sc.WorkItem != nil:
		run.instanceID = EffectiveInstanceID(sc)
		inst, err := s.cfg.Items.GetInstance(ctx, run.instanceID)
		if errors.Is(err, domain.ErrNotFound) {
			run.skip, run.failed = "workflow instance "+run.instanceID+" no longer exists", true
			return run, nil
		}
		if err != nil {
			return run, err
		}
		if why := usable(inst); why != "" {
			run.skip, run.failed = why, true
			return run, nil
		}
		if !sc.WorkItem.SkipIfOpen {
			return run, nil
		}
		open, err := s.openItemOf(ctx, sc, inst)
		if err != nil {
			return run, err
		}
		if open != nil {
			run.skip, run.item = "work item "+open.ID+" of this schedule is still open", open
		}
	}
	return run, nil
}

// openItemOf returns an item sc created in inst that is not at a terminal
// step, or nil.
func (s *Service) openItemOf(ctx context.Context, sc *domain.Schedule, inst *domain.WorkflowInstance) (*domain.WorkItem, error) {
	tmpl, err := s.cfg.Items.GetTemplate(ctx, inst.TemplateID)
	if err != nil {
		return nil, err
	}
	items, err := s.cfg.Items.ListWorkItems(ctx, inst.ID, "", "", "")
	if err != nil {
		return nil, err
	}
	for _, it := range items {
		var f struct {
			ScheduleID string `json:"schedule_id"`
		}
		if len(it.Fields) > 0 && json.Unmarshal(it.Fields, &f) == nil && f.ScheduleID == sc.ID && !isTerminal(tmpl, it.CurrentStepID) {
			return it, nil
		}
	}
	return nil, nil
}

// createItem creates the work item of the run of sc due at dueAt, or returns
// the one an earlier attempt of the run created.
func (s *Service) createItem(ctx context.Context, sc *domain.Schedule, instanceID string, dueAt, firedAt time.Time) (*domain.WorkItem, error) {
	wi := sc.WorkItem
	fields := map[string]any{}
	for k, v := range wi.Fields {
		fields[k] = v
	}
	fields["schedule_id"] = sc.ID
	fields["schedule_name"] = sc.Name
	fields["fired_at"] = firedAt.UTC().Format(time.RFC3339)
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, fmt.Errorf("%w: work_item.fields: %v", domain.ErrValidation, err)
	}
	priority := domain.Priority(wi.Priority)
	if priority == "" {
		priority = domain.PriorityNormal
	}
	item := &domain.WorkItem{
		ID:              scheduledItemID(sc.ID, dueAt),
		InstanceID:      instanceID,
		Title:           expand(wi.Title, sc, firedAt),
		Description:     expand(wi.Description, sc, firedAt),
		AssignedAgentID: firstNonEmpty(wi.AssignedTo, sc.AgentID),
		Priority:        priority,
		Fields:          raw,
	}
	err = s.cfg.Items.CreateScheduledWorkItem(ctx, item, sc.AgentID)
	if errors.Is(err, domain.ErrAlreadyExists) {
		return s.cfg.Items.GetWorkItem(ctx, item.ID)
	}
	if err != nil {
		return nil, err
	}
	return item, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// wakeContext is the context of a wake of sc: its payload, plus the work
// item, instance, schedule and fire time when the run is for a work item.
func wakeContext(sc *domain.Schedule, run itemRun, firedAt time.Time) json.RawMessage {
	if run.item == nil {
		return sc.Payload
	}
	m := map[string]any{}
	if len(sc.Payload) > 0 {
		_ = json.Unmarshal(sc.Payload, &m)
		if m == nil {
			m = map[string]any{}
		}
	}
	m["work_item_id"] = run.item.ID
	m["instance_id"] = run.instanceID
	m["schedule_id"] = sc.ID
	m["fired_at"] = firedAt.UTC().Format(time.RFC3339)
	b, _ := json.Marshal(m)
	return b
}

// WakePrompt is prompt for a wake about work item itemID: {{work_item_id}}
// is replaced with the ID; without it a "Flow work item: <id>" line is added
// (unless the prompt names the item already).
func WakePrompt(prompt, itemID string) string {
	if itemID == "" {
		return prompt
	}
	if strings.Contains(prompt, "{{work_item_id}}") {
		return strings.ReplaceAll(prompt, "{{work_item_id}}", itemID)
	}
	if strings.Contains(prompt, itemID) {
		return prompt
	}
	line := "Flow work item: " + itemID
	if strings.TrimSpace(prompt) == "" {
		return line
	}
	return strings.TrimRight(prompt, "\n") + "\n\n" + line
}
