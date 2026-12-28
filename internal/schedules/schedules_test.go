// SPDX-License-Identifier: Apache-2.0
package schedules_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/infra/webhook"
	"github.com/Work-Fort/Flow/internal/schedules"
	"github.com/Work-Fort/Flow/internal/stdwebhook"
)

func tp(t time.Time) *time.Time { return &t }

func TestValidate(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		s  domain.Schedule
		ok bool
	}{
		"cron":            {domain.Schedule{CronExpr: "*/15 * * * *"}, true},
		"interval":        {domain.Schedule{Interval: time.Minute}, true},
		"run_at":          {domain.Schedule{RunAt: &at}, true},
		"none":            {domain.Schedule{}, false},
		"two":             {domain.Schedule{CronExpr: "* * * * *", Interval: time.Minute}, false},
		"three":           {domain.Schedule{CronExpr: "* * * * *", Interval: time.Minute, RunAt: &at}, false},
		"six fields":      {domain.Schedule{CronExpr: "0 * * * * *"}, false},
		"descriptor":      {domain.Schedule{CronExpr: "@daily"}, false},
		"time zone":       {domain.Schedule{CronExpr: "TZ=Europe/Berlin 0 9 * * *"}, false},
		"bad cron":        {domain.Schedule{CronExpr: "61 * * * *"}, false},
		"short interval":  {domain.Schedule{Interval: time.Millisecond}, false},
		"negative period": {domain.Schedule{Interval: -time.Minute}, false},
	} {
		err := schedules.Validate(evaluators.New(), &tc.s)
		if tc.ok != (err == nil) {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v is not ErrValidation", name, err)
		}
	}
}

func TestRunTimes(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 7, 30, 0, time.UTC)
	cron := &domain.Schedule{CronExpr: "*/15 * * * *", Enabled: true}
	if got := schedules.FirstRun(evaluators.New(), cron, now); !got.Equal(time.Date(2026, 12, 17, 9, 15, 0, 0, time.UTC)) {
		t.Errorf("cron first run = %v", got)
	}
	if got := schedules.NextRun(evaluators.New(), cron, now.Add(8*time.Minute)); !got.Equal(time.Date(2026, 12, 17, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("cron next run = %v", got)
	}
	// Cron is evaluated in UTC whatever the clock's zone.
	if got := schedules.FirstRun(evaluators.New(), &domain.Schedule{CronExpr: "0 9 * * *", Enabled: true}, now.In(time.FixedZone("x", 5*3600))); !got.Equal(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("cron 9:00 UTC first run = %v", got)
	}

	every := &domain.Schedule{Interval: 10 * time.Minute, Enabled: true}
	first := schedules.FirstRun(evaluators.New(), every, now)
	if !first.Equal(now.Add(10 * time.Minute)) {
		t.Errorf("interval first run = %v", first)
	}
	every.NextRunAt = first
	// Firing a little late keeps the rhythm.
	if got := schedules.NextRun(evaluators.New(), every, first.Add(3*time.Second)); !got.Equal(first.Add(10 * time.Minute)) {
		t.Errorf("interval next run = %v", got)
	}
	// After missing whole intervals, runs are not caught up.
	late := first.Add(35 * time.Minute)
	if got := schedules.NextRun(evaluators.New(), every, late); !got.Equal(late.Add(10 * time.Minute)) {
		t.Errorf("interval next run after an outage = %v", got)
	}

	past := now.Add(-time.Hour)
	once := &domain.Schedule{RunAt: &past, Enabled: true}
	if got := schedules.FirstRun(evaluators.New(), once, now); !got.Equal(past) {
		t.Errorf("one-shot in the past fires at once: %v", got)
	}
	if got := schedules.NextRun(evaluators.New(), once, now); got != nil {
		t.Errorf("one-shot next run = %v", got)
	}
	once.LastFiredAt = &now
	if got := schedules.FirstRun(evaluators.New(), once, now); got != nil {
		t.Errorf("fired one-shot first run = %v", got)
	}
	if got := schedules.FirstRun(evaluators.New(), &domain.Schedule{Interval: time.Minute}, now); got != nil {
		t.Errorf("disabled first run = %v", got)
	}
}

type fakeSwitches struct {
	mu  sync.Mutex
	sw  map[string]*domain.AgentSwitch
	err error
}

func (f *fakeSwitches) GetAgentSwitch(_ context.Context, id string) (*domain.AgentSwitch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	sw, ok := f.sw[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return sw, nil
}

type env struct {
	store domain.Store
	svc   *schedules.Service
	now   time.Time
	mu    sync.Mutex
}

func (e *env) clock() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.now = e.now.Add(d)
}

func newEnv(t *testing.T, cfg schedules.Config) *env {
	t.Helper()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	e := &env{store: store, now: time.Now().UTC().Truncate(time.Second)}
	cfg.Store, cfg.Now, cfg.Evaluators = store, e.clock, evaluators.New()
	e.svc = schedules.New(cfg)
	t.Cleanup(e.svc.WaitDeliveries)
	return e
}

func (e *env) pending(t *testing.T, agent string) []*domain.AgentWake {
	t.Helper()
	list, err := e.store.ListPendingAgentWakes(context.Background(), agent, 0, e.clock())
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func (e *env) audit(t *testing.T, ty domain.AuditEventType) int {
	t.Helper()
	list, err := e.store.ListAuditEventsFiltered(context.Background(), domain.AuditFilter{EventType: string(ty)})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

func TestTickFiresAndCoalesces(t *testing.T) {
	e := newEnv(t, schedules.Config{})
	ctx := context.Background()
	sc := &domain.Schedule{Name: "pulse", AgentID: "agent-a", Interval: time.Minute, Prompt: "check in", Enabled: true,
		Labels: map[string]string{"k": "v"}, Payload: json.RawMessage(`{"n":1}`)}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	if len(sc.ID) != len("sch_12345678") || sc.ID[:4] != "sch_" {
		t.Fatalf("id = %q", sc.ID)
	}
	if n := e.svc.Tick(ctx); n != 0 {
		t.Fatalf("fired %d before due", n)
	}
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d, want 1", n)
	}
	got := e.pending(t, "agent-a")
	if len(got) != 1 {
		t.Fatalf("pending = %d", len(got))
	}
	w := got[0]
	if w.Reason != domain.WakeReasonSchedule || w.ScheduleID != sc.ID || w.Prompt != "check in" || w.Name != "pulse" ||
		w.Labels["k"] != "v" || string(w.Context) != `{"n":1}` || w.WakeID[:4] != "wak_" ||
		!w.ExpiresAt.Equal(e.clock().Add(domain.DefaultWakeTTL)) {
		t.Fatalf("wake = %+v", w)
	}
	stored, _ := e.store.GetSchedule(ctx, sc.ID)
	if stored.LastFiredAt == nil || !stored.LastFiredAt.Equal(e.clock()) || !stored.NextRunAt.Equal(e.clock().Add(time.Minute)) {
		t.Fatalf("after firing: last %v next %v", stored.LastFiredAt, stored.NextRunAt)
	}

	// The agent is away: more firings leave one pending wake.
	for range 3 {
		e.advance(time.Minute)
		e.svc.Tick(ctx)
	}
	got = e.pending(t, "agent-a")
	if len(got) != 1 || got[0].WakeID == w.WakeID || got[0].Seq <= w.Seq {
		t.Fatalf("pending after storm = %+v", got)
	}
	if n := e.audit(t, domain.AuditEventScheduleFired); n != 4 {
		t.Fatalf("schedule_fired events = %d", n)
	}

	// Expired wakes are purged.
	e.advance(domain.DefaultWakeTTL + time.Hour)
	if err := e.svc.Store().DeleteSchedule(ctx, sc.ID); err != nil {
		t.Fatal(err)
	}
	e.svc.Purge(ctx)
	if _, err := e.store.GetAgentWake(ctx, got[0].WakeID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired wake survived: %v", err)
	}
}

func TestChangedScheduleDoesNotFire(t *testing.T) {
	e := newEnv(t, schedules.Config{})
	ctx := context.Background()
	sc := &domain.Schedule{AgentID: "agent-a", Interval: time.Minute, Enabled: true}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Minute)
	due, err := e.store.ListDueSchedules(ctx, e.clock(), 10)
	if err != nil || len(due) != 1 {
		t.Fatalf("due = %v, %v", due, err)
	}
	// Disabled between the listing and the firing (or fired by another Flow).
	before := *sc
	sc.Enabled = false
	if err := e.svc.Update(ctx, &before, sc); err != nil {
		t.Fatal(err)
	}
	if n := e.svc.Tick(ctx); n != 0 {
		t.Fatalf("fired %d", n)
	}
	if got := len(e.pending(t, "agent-a")); got != 0 {
		t.Fatalf("%d wakes", got)
	}
	if stored, _ := e.store.GetSchedule(ctx, sc.ID); stored.Enabled {
		t.Fatal("the tick enabled the schedule again")
	}
}

func TestOneShotDisablesItself(t *testing.T) {
	e := newEnv(t, schedules.Config{})
	ctx := context.Background()
	sc := &domain.Schedule{AgentID: "agent-a", RunAt: tp(e.clock().Add(30 * time.Second)), Enabled: true}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d", n)
	}
	stored, _ := e.store.GetSchedule(ctx, sc.ID)
	if stored.Enabled || stored.NextRunAt != nil || stored.LastFiredAt == nil {
		t.Fatalf("one-shot after firing = %+v", stored)
	}
	e.advance(time.Hour)
	if n := e.svc.Tick(ctx); n != 0 {
		t.Fatalf("one-shot fired again")
	}
	// Moving run_at arms it again.
	before := *stored
	stored.Enabled, stored.RunAt = true, tp(e.clock().Add(time.Minute))
	if err := e.svc.Update(ctx, &before, stored); err != nil {
		t.Fatal(err)
	}
	if stored.NextRunAt == nil || stored.LastFiredAt != nil {
		t.Fatalf("re-armed one-shot = %+v", stored)
	}
}

func TestHiveSwitch(t *testing.T) {
	sw := &fakeSwitches{sw: map[string]*domain.AgentSwitch{
		"off":      {Enabled: false, Step: "off"},
		"draining": {Enabled: true, Step: "draining"},
		"on":       {Enabled: true, Step: "on"},
		"failed":   {Enabled: true, Step: "failed"},
	}}
	e := newEnv(t, schedules.Config{Switches: sw})
	ctx := context.Background()
	ids := map[string]string{}
	for _, agent := range []string{"off", "draining", "on", "failed", "unknown"} {
		sc := &domain.Schedule{AgentID: agent, Interval: time.Minute, Enabled: true}
		if err := e.svc.Create(ctx, sc); err != nil {
			t.Fatal(err)
		}
		ids[agent] = sc.ID
	}
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 3 {
		t.Fatalf("fired %d, want on, failed and unknown", n)
	}
	for agent, want := range map[string]int{"off": 0, "draining": 0, "on": 1, "failed": 1, "unknown": 1} {
		if got := len(e.pending(t, agent)); got != want {
			t.Errorf("%s: %d wakes, want %d", agent, got, want)
		}
	}
	// Switched off: the run is skipped, and the next one scheduled.
	off, _ := e.store.GetSchedule(ctx, ids["off"])
	if off.LastFiredAt != nil || !off.NextRunAt.After(e.clock()) {
		t.Errorf("suppressed schedule = %+v", off)
	}
	if n := e.audit(t, domain.AuditEventScheduleSuppressed); n != 1 {
		t.Errorf("schedule_suppressed events = %d", n)
	}
	// Mid-switch: the run waits, and fires once the switch settled.
	draining, _ := e.store.GetSchedule(ctx, ids["draining"])
	if draining.NextRunAt.After(e.clock()) {
		t.Errorf("deferred schedule moved on: %v", draining.NextRunAt)
	}
	sw.mu.Lock()
	sw.sw["draining"].Step = "on"
	sw.mu.Unlock()
	e.svc.Tick(ctx)
	if got := len(e.pending(t, "draining")); got != 1 {
		t.Errorf("settled agent has %d wakes", got)
	}
	// Hive unreachable: fire anyway.
	sw.mu.Lock()
	sw.err = errors.New("connection refused")
	sw.mu.Unlock()
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 5 {
		t.Errorf("with Hive down fired %d, want 5", n)
	}
}

func TestEnqueueWakeAndFrame(t *testing.T) {
	e := newEnv(t, schedules.Config{WakeTTL: time.Hour})
	ctx := context.Background()
	signal, done := e.svc.Hub().Subscribe("agent-a")
	defer done()
	w, err := e.svc.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: "agent-a", Reason: domain.WakeReasonMention, Prompt: "dropped"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-signal:
	default:
		t.Fatal("no signal")
	}
	if w.Prompt != "" || w.Reason != domain.WakeReasonMention || !w.ExpiresAt.Equal(e.clock().Add(time.Hour)) {
		t.Fatalf("mention wake = %+v", w)
	}
	if _, err := e.svc.EnqueueWake(ctx, &flowv1.AgentWake{}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("wake without agent: %v", err)
	}
	manual, err := e.svc.EnqueueWake(ctx, &flowv1.AgentWake{AgentId: "agent-a", Prompt: "do it", Labels: map[string]string{"a": "b"}})
	if err != nil || manual.Reason != domain.WakeReasonManual {
		t.Fatalf("manual wake = %+v, %v", manual, err)
	}

	frame, err := schedules.WakeFrame(manual)
	if err != nil {
		t.Fatal(err)
	}
	var back flowv1.AgentWake
	ty, at, err := wire.UnmarshalStandardWebhook(frame, &back)
	if err != nil || ty != "agent.wake" || !at.Equal(manual.FiredAt) {
		t.Fatalf("frame %s: %q %v %v", frame, ty, at, err)
	}
	if back.GetWakeId() != manual.WakeID || back.GetPrompt() != "do it" || back.GetReason() != "manual" ||
		back.GetLabels()["a"] != "b" || back.GetMeta().GetSource() != "flow" {
		t.Fatalf("decoded wake = %v", &back)
	}
	var raw map[string]any
	_ = json.Unmarshal(frame, &raw)
	if data := raw["data"].(map[string]any); data["wake_id"] != manual.WakeID || data["agent_id"] != "agent-a" {
		t.Fatalf("frame data is not snake_case ProtoJSON: %s", frame)
	}
}

func TestWebhookTarget(t *testing.T) {
	const secret = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
	verifier, err := stdwebhook.NewVerifier(secret)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan *flowv1.ScheduleFired, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if _, err := verifier.Verify(r.Header, body); err != nil {
			t.Errorf("signature: %v", err)
		}
		var ev flowv1.ScheduleFired
		if ty, _, err := wire.UnmarshalStandardWebhook(body, &ev); err != nil || ty != "schedule.fired" {
			t.Errorf("body %s: %q %v", body, ty, err)
		}
		got <- &ev
	}))
	defer srv.Close()

	unsigned := newEnv(t, schedules.Config{})
	if err := unsigned.svc.Create(context.Background(), &domain.Schedule{Target: srv.URL, Interval: time.Minute, Enabled: true}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("webhook target without a secret: %v", err)
	}

	e := newEnv(t, schedules.Config{Webhooks: webhook.New(verifier)})
	ctx := context.Background()
	sc := &domain.Schedule{Name: "hook", Target: srv.URL, Interval: time.Minute, Enabled: true, Prompt: "p",
		Payload: json.RawMessage(`{"x":"y"}`)}
	if err := e.svc.Create(ctx, sc); err != nil {
		t.Fatal(err)
	}
	e.advance(time.Minute)
	if n := e.svc.Tick(ctx); n != 1 {
		t.Fatalf("fired %d", n)
	}
	select {
	case ev := <-got:
		if ev.GetScheduleId() != sc.ID || ev.GetAttempt() != 1 || ev.GetPrompt() != "p" || ev.GetPayload().AsMap()["x"] != "y" {
			t.Fatalf("event = %v", ev)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no webhook")
	}
}
