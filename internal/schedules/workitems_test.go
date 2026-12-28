// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// items gives the scheduler the store and the workflow engine.
type items struct {
	domain.Store
	svc *workflow.Service
}

func (i items) CreateScheduledWorkItem(ctx context.Context, w *domain.WorkItem, wakes string) error {
	return i.svc.CreateScheduledWorkItem(ctx, w, wakes)
}

type itemEnv struct {
	*env
	wf *workflow.Service
}

// newItemEnv is an env whose scheduler can create work items, with a
// template todo -> review (gate) -> scheduled (timed wake on publish_at) ->
// done, and scheduled -> todo, in instance "ins".
func newItemEnv(t *testing.T, cfg schedules.Config, tw *domain.StepTimedWake) *itemEnv {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &env{store: store, now: time.Now().UTC().Truncate(time.Second)}
	wf := workflow.New(store, nil, evaluators.New())
	cfg.Store, cfg.Now, cfg.Evaluators, cfg.Items = store, e.clock, evaluators.New(), items{Store: store, svc: wf}
	e.svc = schedules.New(cfg)
	t.Cleanup(e.svc.WaitDeliveries)

	ctx := context.Background()
	if tw == nil {
		tw = &domain.StepTimedWake{AtField: "publish_at", DefaultTimeUTC: "14:00"}
	}
	tmpl := &domain.WorkflowTemplate{ID: "tpl", Name: "tpl",
		Steps: []domain.Step{
			{ID: "stp_todo", TemplateID: "tpl", Key: "todo", Name: "Todo", Type: domain.StepTypeTask, Position: 0},
			{ID: "stp_review", TemplateID: "tpl", Key: "review", Name: "Review", Type: domain.StepTypeGate, Position: 1,
				Approval: &domain.ApprovalConfig{Mode: domain.ApprovalModeAny, RequiredApprovers: 1}},
			{ID: "stp_sched", TemplateID: "tpl", Key: "scheduled", Name: "Scheduled", Type: domain.StepTypeTask, Position: 2, TimedWake: tw},
			{ID: "stp_done", TemplateID: "tpl", Key: "done", Name: "Done", Type: domain.StepTypeTask, Position: 3},
		},
		Transitions: []domain.Transition{
			{ID: "trn_review", TemplateID: "tpl", Key: "review", Name: "Review", FromStepID: "stp_todo", ToStepID: "stp_review"},
			{ID: "trn_approved", TemplateID: "tpl", Key: "approved", Name: "Approved", FromStepID: "stp_review", ToStepID: "stp_sched"},
			{ID: "trn_publish", TemplateID: "tpl", Key: "publish", Name: "Publish", FromStepID: "stp_sched", ToStepID: "stp_done"},
			{ID: "trn_back", TemplateID: "tpl", Key: "back", Name: "Back", FromStepID: "stp_sched", ToStepID: "stp_todo"},
			{ID: "trn_direct", TemplateID: "tpl", Key: "direct", Name: "Direct", FromStepID: "stp_todo", ToStepID: "stp_sched"},
		},
	}
	if err := store.CreateTemplate(ctx, tmpl); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", Name: "ins"}); err != nil {
		t.Fatal(err)
	}
	return &itemEnv{env: e, wf: wf}
}

func (e *itemEnv) items(t *testing.T) []*domain.WorkItem {
	t.Helper()
	list, err := e.store.ListWorkItems(context.Background(), "ins", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (e *itemEnv) auditEvents(t *testing.T, ty domain.AuditEventType) []*domain.AuditEvent {
	t.Helper()
	list, err := e.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(ty)})
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func fieldsOf(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	m := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestScheduleCreatesWorkItem(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	var hooked []schedules.FiredRun
	e.svc.OnFired(func(_ context.Context, r schedules.FiredRun) { hooked = append(hooked, r) })

	sc := &domain.Schedule{Name: "standup", AgentID: "agent-a", InstanceID: "ins", Interval: time.Hour, Enabled: true,
		Prompt: "Run the standup in {{work_item_id}}.", Payload: json.RawMessage(`{"team":"x"}`),
		WorkItem: &domain.ScheduleWorkItem{Title: "{{schedule.name}} {{date}} {{time}}", Description: "fired {{fired_at}}",
			Priority: "high", Fields: map[string]any{"kind": "standup"}}}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d", n)
	}
	now := e.clock()
	list := e.items(t)
	if len(list) != 1 {
		t.Fatalf("items = %d", len(list))
	}
	it := list[0]
	f := fieldsOf(t, it.Fields)
	if it.Title != "standup "+now.Format(time.DateOnly)+" "+now.Format("15:04") || it.Description != "fired "+now.Format(time.RFC3339) ||
		it.Priority != domain.PriorityHigh || it.AssignedAgentID != "agent-a" || it.CurrentStepID != "stp_todo" ||
		f["kind"] != "standup" || f["schedule_id"] != sc.ID || f["schedule_name"] != "standup" || f["fired_at"] != now.Format(time.RFC3339) {
		t.Fatalf("item = %+v fields %v", it, f)
	}
	wakes := e.pending(t, "agent-a")
	if len(wakes) != 1 {
		t.Fatalf("wakes = %d", len(wakes))
	}
	w := wakes[0]
	c := fieldsOf(t, w.Context)
	if w.WorkItemID != it.ID || w.Prompt != "Run the standup in "+it.ID+"." || c["work_item_id"] != it.ID ||
		c["instance_id"] != "ins" || c["schedule_id"] != sc.ID || c["fired_at"] != now.Format(time.RFC3339) || c["team"] != "x" {
		t.Fatalf("wake = %+v context %v", w, c)
	}
	fired := e.auditEvents(t, domain.AuditEventScheduleFired)
	if len(fired) != 1 || fired[0].WorkflowID != "ins" || fieldsOf(t, fired[0].Payload)["work_item_id"] != it.ID {
		t.Fatalf("schedule_fired = %+v", fired)
	}
	if len(hooked) != 1 || hooked[0].WorkItem == nil || hooked[0].WorkItem.ID != it.ID || hooked[0].InstanceID != "ins" || hooked[0].Wake == nil {
		t.Fatalf("schedule.fired hooks = %+v", hooked)
	}

	// The next run makes another item; the agent finds both wakes (they
	// are about different items).
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("second run fired %d", n)
	}
	if got := len(e.items(t)); got != 2 {
		t.Fatalf("items after second run = %d", got)
	}
	if got := e.pending(t, "agent-a"); len(got) != 2 || got[0].WorkItemID == got[1].WorkItemID {
		t.Fatalf("pending wakes = %+v", got)
	}
}

func TestScheduledItemIsIdempotentPerRun(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	sc := &domain.Schedule{Name: "s", AgentID: "agent-a", Interval: time.Hour, Enabled: true,
		WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins", Title: "t"}}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	// An earlier attempt of the run created the item, then stopped.
	id := schedules.ScheduledItemID(sc.ID, *sc.NextRunAt)
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: "earlier attempt"}, ""); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d", n)
	}
	list := e.items(t)
	if len(list) != 1 || list[0].ID != id {
		t.Fatalf("items = %+v", list)
	}
	if w := e.pending(t, "agent-a"); len(w) != 1 || w[0].WorkItemID != id || !strings.HasSuffix(w[0].Prompt, "Flow work item: "+id) {
		t.Fatalf("wakes = %+v", w)
	}
}

func TestScheduleSkipIfOpen(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	sc := &domain.Schedule{Name: "s", AgentID: "agent-a", InstanceID: "ins", Interval: time.Hour, Enabled: true,
		WorkItem: &domain.ScheduleWorkItem{Title: "t", SkipIfOpen: true}}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	e.svc.Tick(ctx)
	first := e.items(t)
	if len(first) != 1 {
		t.Fatalf("items = %d", len(first))
	}
	if _, err := e.store.AckAgentWake(ctx, e.pending(t, "agent-a")[0].WakeID, e.clock()); err != nil {
		t.Fatal(err)
	}
	// Still open: the run is skipped, no item and no wake.
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 0 {
		t.Fatalf("fired %d while an item is open", n)
	}
	if len(e.items(t)) != 1 || len(e.pending(t, "agent-a")) != 0 || len(e.auditEvents(t, domain.AuditEventScheduleSuppressed)) != 1 {
		t.Fatal("a run with an open item made an item or a wake")
	}
	// Closed: the next run makes a new one.
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: first[0].ID, TransitionID: "trn_direct"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: first[0].ID, TransitionID: "trn_publish"}); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 1 || len(e.items(t)) != 2 {
		t.Fatalf("fired %d, items %d after the item closed", n, len(e.items(t)))
	}
}

func TestScheduledItemSwitchedOffAgent(t *testing.T) {
	sw := &fakeSwitches{sw: map[string]*domain.AgentSwitch{"agent-a": {Enabled: false, Step: "off"}}}
	e := newItemEnv(t, schedules.Config{Switches: sw}, nil)
	ctx := context.Background()
	sc := &domain.Schedule{AgentID: "agent-a", InstanceID: "ins", Interval: time.Hour, Enabled: true,
		WorkItem: &domain.ScheduleWorkItem{Title: "t"}}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	e.svc.Tick(ctx)
	if len(e.items(t)) != 0 || len(e.pending(t, "agent-a")) != 0 {
		t.Fatal("a suppressed run created a work item or a wake")
	}
	// Mid-switch: deferred, nothing either.
	sw.sw["agent-a"] = &domain.AgentSwitch{Enabled: true, Step: "starting"}
	e.advance(time.Hour)
	e.svc.Tick(ctx)
	if len(e.items(t)) != 0 {
		t.Fatal("a deferred run created a work item")
	}
}

func TestScheduledItemTargetGone(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	if err := e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_gone", TemplateID: "tpl", Name: "gone"}); err != nil {
		t.Fatal(err)
	}
	if err := e.store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_old", TemplateID: "tpl", Name: "old"}); err != nil {
		t.Fatal(err)
	}
	mk := func(inst string) *domain.Schedule {
		sc := &domain.Schedule{AgentID: "agent-" + inst, Interval: time.Hour, Enabled: true,
			WorkItem: &domain.ScheduleWorkItem{InstanceID: inst, Title: "t"}}
		if err := e.svc.Create(ctx, sc); err != nil {
			t.Fatal(err)
		}
		return sc
	}
	gone, old, ok := mk("ins_gone"), mk("ins_old"), mk("ins")
	if err := e.store.DeleteInstance(ctx, "ins_gone"); err != nil {
		t.Fatal(err)
	}
	inst, _ := e.store.GetInstance(ctx, "ins_old")
	inst.Status = domain.InstanceStatusArchived
	if err := e.store.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d, want only the healthy schedule", n)
	}
	if len(e.pending(t, "agent-ins")) != 1 || len(e.pending(t, "agent-ins_gone")) != 0 || len(e.pending(t, "agent-ins_old")) != 0 {
		t.Fatal("wrong wakes")
	}
	if failed := e.auditEvents(t, domain.AuditEventScheduleDeliveryFailed); len(failed) != 2 {
		t.Fatalf("schedule_delivery_failed = %d", len(failed))
	}
	// The schedules stay, to fire again.
	for _, sc := range []*domain.Schedule{gone, old, ok} {
		if got, _ := e.store.GetSchedule(ctx, sc.ID); !got.Enabled || got.NextRunAt == nil || !got.NextRunAt.After(e.clock()) {
			t.Fatalf("schedule %s after the run = %+v", sc.ID, got)
		}
	}
	// A deleted target is refused when saving.
	if err := e.svc.Create(ctx, &domain.Schedule{AgentID: "a", Interval: time.Hour, Enabled: true,
		WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins_gone", Title: "t"}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("schedule for a deleted instance: %v", err)
	}
}

func TestScheduleWorkItemValidation(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_x", InstanceID: "ins", Title: "x"}, ""); err != nil {
		t.Fatal(err)
	}
	for name, sc := range map[string]*domain.Schedule{
		"no title":       {WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins"}},
		"no instance":    {WorkItem: &domain.ScheduleWorkItem{Title: "t"}},
		"bad priority":   {WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins", Title: "t", Priority: "urgent"}},
		"both":           {WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins", Title: "t"}, WorkItemID: "wi_x"},
		"missing item":   {WorkItemID: "wi_none"},
		"step, no item":  {OnlyInStepID: "stp_todo"},
		"foreign step":   {WorkItemID: "wi_x", OnlyInStepID: "stp_nope"},
		"other instance": {WorkItemID: "wi_x", InstanceID: "ins_other"},
	} {
		sc.AgentID, sc.Interval, sc.Enabled = "a", time.Hour, true
		if err := e.svc.Create(ctx, sc); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := &domain.Schedule{AgentID: "a", Interval: time.Hour, Enabled: true, WorkItemID: "wi_x", OnlyInStepID: "stp_todo"}
	if err := e.svc.Create(ctx, ok); err != nil || ok.InstanceID != "ins" {
		t.Fatalf("bound schedule: %v (instance %q)", err, ok.InstanceID)
	}
	// Without Items, such schedules are refused.
	plain := newEnv(t, schedules.Config{})
	if err := plain.svc.Create(ctx, &domain.Schedule{AgentID: "a", Interval: time.Hour, Enabled: true,
		WorkItem: &domain.ScheduleWorkItem{InstanceID: "ins", Title: "t"}}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("without Items: %v", err)
	}
}

func TestBoundScheduleLifecycle(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_b", InstanceID: "ins", Title: "b"}, ""); err != nil {
		t.Fatal(err)
	}
	at := e.clock().Add(time.Hour)
	bind := func(step string) *domain.Schedule {
		sc := &domain.Schedule{AgentID: "agent-b", RunAt: &at, Enabled: true, WorkItemID: "wi_b", OnlyInStepID: step, Prompt: "check"}
		if err := e.svc.Create(ctx, sc); err != nil {
			t.Fatal(err)
		}
		return sc
	}
	inTodo, anyStep, inSched := bind("stp_todo"), bind(""), bind("stp_sched")

	// Leaving todo cancels the todo-bound schedule only.
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_b", TransitionID: "trn_direct"}); err != nil {
		t.Fatal(err)
	}
	get := func(sc *domain.Schedule) *domain.Schedule {
		got, err := e.store.GetSchedule(ctx, sc.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if get(inTodo).Enabled || !get(anyStep).Enabled || !get(inSched).Enabled {
		t.Fatalf("after leaving todo: todo %v any %v sched %v", get(inTodo).Enabled, get(anyStep).Enabled, get(inSched).Enabled)
	}
	if list, err := e.store.ListSchedules(ctx, domain.ScheduleFilter{WorkItemID: "wi_b"}); err != nil || len(list) != 3 {
		t.Fatalf("schedules of wi_b = %d, %v", len(list), err)
	}

	// Firing: the wake is about the item, the audit event in its timeline.
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 2 {
		t.Fatalf("fired %d", n)
	}
	for _, w := range e.pending(t, "agent-b") {
		if w.WorkItemID != "wi_b" || w.Prompt != "check\n\nFlow work item: wi_b" || fieldsOf(t, w.Context)["work_item_id"] != "wi_b" {
			t.Fatalf("wake = %+v", w)
		}
	}
	for _, ev := range e.auditEvents(t, domain.AuditEventScheduleFired) {
		if ev.WorkflowID != "ins" || fieldsOf(t, ev.Payload)["work_item_id"] != "wi_b" {
			t.Fatalf("schedule_fired = %+v", ev)
		}
	}

	// Reaching a terminal step cancels every bound schedule.
	again := &domain.Schedule{AgentID: "agent-b", Interval: time.Hour, Enabled: true, WorkItemID: "wi_b"}
	if err := e.svc.Create(ctx, again); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_b", TransitionID: "trn_publish"}); err != nil {
		t.Fatal(err)
	}
	if get(again).Enabled {
		t.Fatal("terminal step left a bound schedule enabled")
	}
}

func TestBoundScheduleFireTimeGuard(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_g", InstanceID: "ins", Title: "g"}, ""); err != nil {
		t.Fatal(err)
	}
	at := e.clock().Add(time.Minute)
	sc := &domain.Schedule{AgentID: "agent-g", RunAt: &at, Enabled: true, WorkItemID: "wi_g", OnlyInStepID: "stp_todo"}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	// The item moves without Flow's engine noticing (say, another replica
	// before an upgrade): the run is suppressed and the schedule disabled.
	it, _ := e.store.GetWorkItem(ctx, "wi_g")
	it.CurrentStepID = "stp_sched"
	if err := e.store.UpdateWorkItem(ctx, it); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 0 || len(e.pending(t, "agent-g")) != 0 {
		t.Fatalf("fired %d for an item that left its step", n)
	}
	if got, _ := e.store.GetSchedule(ctx, sc.ID); got.Enabled || got.NextRunAt != nil {
		t.Fatalf("schedule after the guard = %+v", got)
	}
	if n := len(e.auditEvents(t, domain.AuditEventScheduleSuppressed)); n != 1 {
		t.Fatalf("schedule_suppressed = %d", n)
	}
}

func TestTimedWake(t *testing.T) {
	e := newItemEnv(t, schedules.Config{}, nil)
	ctx := context.Background()
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_t", InstanceID: "ins", Title: "Post", AssignedAgentID: "agent-p"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_t", TransitionID: "trn_review"}); err != nil {
		t.Fatal(err)
	}
	managed := func() *domain.Schedule {
		t.Helper()
		list, err := e.store.ListSchedules(ctx, domain.ScheduleFilter{WorkItemID: "wi_t"})
		if err != nil {
			t.Fatal(err)
		}
		switch len(list) {
		case 0:
			return nil
		case 1:
			return list[0]
		}
		t.Fatalf("%d schedules for wi_t", len(list))
		return nil
	}
	patch := func(v string) error {
		raw := json.RawMessage(v)
		_, err := e.wf.PatchWorkItem(ctx, "wi_t", &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"publish_at": raw}})
		return err
	}

	// A bad date is refused with the approval, which is not recorded.
	_, err := e.wf.ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: "wi_t", AgentID: "kaz",
		FieldsPatch: map[string]json.RawMessage{"publish_at": json.RawMessage(`"next tuesday"`)}})
	if !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("approve with a bad date: %v", err)
	}
	if apr, _ := e.store.ListApprovals(ctx, "wi_t", "stp_review"); len(apr) != 0 {
		t.Fatal("refused approval was recorded")
	}

	// Approving with the date sets it, advances and arms the wake at once.
	it, err := e.wf.ApproveItem(ctx, workflow.ApproveRequest{WorkItemID: "wi_t", AgentID: "kaz",
		FieldsPatch: map[string]json.RawMessage{"publish_at": json.RawMessage(`"2026-12-20"`)}})
	if err != nil {
		t.Fatal(err)
	}
	if it.CurrentStepID != "stp_sched" || fieldsOf(t, it.Fields)["publish_at"] != "2026-12-20" {
		t.Fatalf("approved item = %+v", it)
	}
	sc := managed()
	want := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)
	if sc == nil || !sc.Enabled || sc.RunAt == nil || !sc.RunAt.Equal(want) || !sc.NextRunAt.Equal(want) ||
		sc.AgentID != "agent-p" || sc.OnlyInStepID != "stp_sched" || sc.InstanceID != "ins" ||
		sc.Labels[domain.ScheduleLabelManaged] != domain.ScheduleManagedTimedWake || !strings.Contains(sc.Prompt, "Post") {
		t.Fatalf("armed schedule = %+v", sc)
	}

	// Changing the field reschedules the same schedule.
	if err := patch(`"2026-12-21T09:30:00+01:00"`); err != nil {
		t.Fatal(err)
	}
	if got := managed(); got.ID != sc.ID || !got.RunAt.Equal(time.Date(2026, 12, 21, 8, 30, 0, 0, time.UTC)) || !got.Enabled {
		t.Fatalf("rescheduled = %+v", got)
	}
	if err := patch(`"21/12/2026"`); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("patch with a bad date: %v", err)
	}
	// Clearing it cancels; setting it again arms.
	if err := patch(`null`); err != nil {
		t.Fatal(err)
	}
	if got := managed(); got.Enabled || got.NextRunAt != nil {
		t.Fatalf("after clearing = %+v", got)
	}
	past := e.clock().Add(-time.Minute).Format(time.RFC3339)
	if err := patch(`"` + past + `"`); err != nil {
		t.Fatal(err)
	}
	if got := managed(); !got.Enabled {
		t.Fatalf("after setting again = %+v", got)
	}

	// It fires: the assignee is woken about the item.
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d", n)
	}
	w := e.pending(t, "agent-p")
	if len(w) != 1 || w[0].WorkItemID != "wi_t" || !strings.Contains(w[0].Prompt, "wi_t") || strings.Contains(w[0].Prompt, "{{") {
		t.Fatalf("wakes = %+v", w)
	}
	// A patch that does not change the time does not arm it again.
	if _, err := e.wf.PatchWorkItem(ctx, "wi_t", &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"other": json.RawMessage(`1`)}}); err != nil {
		t.Fatal(err)
	}
	if got := managed(); got.Enabled {
		t.Fatalf("fired wake armed again by an unrelated patch: %+v", got)
	}

	// Leaving the step cancels; coming back arms it again.
	if err := patch(`"2027-01-05T10:00:00Z"`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_t", TransitionID: "trn_back"}); err != nil {
		t.Fatal(err)
	}
	if got := managed(); got.Enabled {
		t.Fatalf("after leaving the step = %+v", got)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_t", TransitionID: "trn_direct"}); err != nil {
		t.Fatal(err)
	}
	if got := managed(); !got.Enabled || !got.RunAt.Equal(time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("after coming back = %+v", got)
	}
	// Closing cancels.
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_t", TransitionID: "trn_publish"}); err != nil {
		t.Fatal(err)
	}
	if got := managed(); got.Enabled {
		t.Fatalf("after closing = %+v", got)
	}
}

func TestTimedWakeStrictDates(t *testing.T) {
	// Without default_time_utc, bare dates are refused; agent_id wins over
	// the assignee.
	e := newItemEnv(t, schedules.Config{}, &domain.StepTimedWake{AtField: "due", AgentID: "agent-step", Prompt: "Due: {{item.title}} ({{work_item_id}})"})
	ctx := context.Background()
	if err := e.wf.CreateScheduledWorkItem(ctx, &domain.WorkItem{ID: "wi_s", InstanceID: "ins", Title: "S", AssignedAgentID: "agent-p",
		Fields: json.RawMessage(`{"due":"2026-12-20"}`)}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_s", TransitionID: "trn_direct"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("entering with a bare date: %v", err)
	}
	if it, _ := e.store.GetWorkItem(ctx, "wi_s"); it.CurrentStepID != "stp_todo" {
		t.Fatalf("refused transition moved the item to %s", it.CurrentStepID)
	}
	if _, err := e.wf.PatchWorkItem(ctx, "wi_s", &domain.WorkItemPatch{FieldsPatch: map[string]json.RawMessage{"due": json.RawMessage(`"2026-12-20T08:00:00Z"`)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.wf.TransitionItem(ctx, workflow.TransitionRequest{WorkItemID: "wi_s", TransitionID: "trn_direct"}); err != nil {
		t.Fatal(err)
	}
	list, _ := e.store.ListSchedules(ctx, domain.ScheduleFilter{WorkItemID: "wi_s"})
	if len(list) != 1 || list[0].AgentID != "agent-step" || list[0].Prompt != "Due: S ({{work_item_id}})" {
		t.Fatalf("schedules = %+v", list)
	}
	if err := (&domain.StepTimedWake{AtField: "x", DefaultTimeUTC: "25:00"}).Validate(); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad default_time_utc: %v", err)
	}
	if err := (&domain.StepTimedWake{}).Validate(); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("no at_field: %v", err)
	}
}
