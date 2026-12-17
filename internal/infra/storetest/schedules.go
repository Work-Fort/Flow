// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunSchedules runs the ScheduleStore contract tests.
func RunSchedules(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	at := func(sec int) *time.Time {
		v := time.Date(2026, 12, 17, 9, 0, sec, 123456000, time.UTC)
		return &v
	}

	cron := &domain.Schedule{
		ID: "sch_cron", Name: "daily", AgentID: "agent-a", ProjectID: "prj", InstanceID: "ins",
		CronExpr: "0 9 * * *", Prompt: "check in", Target: "", Enabled: true, NextRunAt: at(10),
		Labels: map[string]string{"k": "v"}, Payload: json.RawMessage(`{"a":1}`), Metadata: json.RawMessage(`{"m":"x"}`),
		CreatedBy: "agent-a",
	}
	must(s.CreateSchedule(ctx, cron))
	if err := s.CreateSchedule(ctx, &domain.Schedule{ID: "sch_cron", AgentID: "x", Interval: time.Minute}); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate id: %v, want ErrAlreadyExists", err)
	}
	must(s.CreateSchedule(ctx, &domain.Schedule{ID: "sch_every", Name: "pulse", AgentID: "agent-b", Interval: 90 * time.Second, Enabled: true, NextRunAt: at(5)}))
	must(s.CreateSchedule(ctx, &domain.Schedule{ID: "sch_once", Name: "once", AgentID: "agent-a", RunAt: at(30), Enabled: true, NextRunAt: at(30)}))
	must(s.CreateSchedule(ctx, &domain.Schedule{ID: "sch_off", Name: "off", AgentID: "agent-a", Interval: time.Hour, Enabled: false}))

	got, err := s.GetSchedule(ctx, "sch_cron")
	must(err)
	if got.Name != "daily" || got.CronExpr != "0 9 * * *" || got.Prompt != "check in" || !got.Enabled ||
		got.NextRunAt == nil || !got.NextRunAt.Equal(*at(10)) || got.LastFiredAt != nil || got.RunAt != nil ||
		!reflect.DeepEqual(got.Labels, map[string]string{"k": "v"}) || string(got.Payload) != `{"a":1}` ||
		string(got.Metadata) != `{"m":"x"}` || got.CreatedBy != "agent-a" || got.ProjectID != "prj" || got.InstanceID != "ins" {
		t.Fatalf("stored schedule = %+v", got)
	}
	if every, err := s.GetSchedule(ctx, "sch_every"); err != nil || every.Interval != 90*time.Second || every.Labels != nil || every.Payload != nil {
		t.Fatalf("interval schedule = %+v, %v", every, err)
	}
	if once, err := s.GetSchedule(ctx, "sch_once"); err != nil || once.RunAt == nil || !once.RunAt.Equal(*at(30)) {
		t.Fatalf("one-shot schedule = %+v, %v", once, err)
	}
	if _, err := s.GetSchedule(ctx, "sch_none"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing schedule: %v", err)
	}

	ids := func(list []*domain.Schedule) []string {
		out := []string{}
		for _, sc := range list {
			out = append(out, sc.ID)
		}
		return out
	}
	enabled, disabled := true, false
	for name, tc := range map[string]struct {
		f    domain.ScheduleFilter
		want []string
	}{
		"all":      {domain.ScheduleFilter{}, []string{"sch_cron", "sch_every", "sch_once", "sch_off"}},
		"agent":    {domain.ScheduleFilter{AgentID: "agent-a"}, []string{"sch_cron", "sch_once", "sch_off"}},
		"project":  {domain.ScheduleFilter{ProjectID: "prj"}, []string{"sch_cron"}},
		"instance": {domain.ScheduleFilter{InstanceID: "ins"}, []string{"sch_cron"}},
		"name":     {domain.ScheduleFilter{Name: "pulse"}, []string{"sch_every"}},
		"enabled":  {domain.ScheduleFilter{AgentID: "agent-a", Enabled: &enabled}, []string{"sch_cron", "sch_once"}},
		"disabled": {domain.ScheduleFilter{Enabled: &disabled}, []string{"sch_off"}},
	} {
		list, err := s.ListSchedules(ctx, tc.f)
		must(err)
		if !reflect.DeepEqual(ids(list), tc.want) {
			t.Errorf("%s: %v, want %v", name, ids(list), tc.want)
		}
	}

	due, err := s.ListDueSchedules(ctx, *at(10), 10)
	must(err)
	if !reflect.DeepEqual(ids(due), []string{"sch_every", "sch_cron"}) {
		t.Fatalf("due at :10 = %v", ids(due))
	}
	if due, _ := s.ListDueSchedules(ctx, *at(59), 1); !reflect.DeepEqual(ids(due), []string{"sch_every"}) {
		t.Fatalf("due with limit 1 = %v", ids(due))
	}

	// A run is claimed once, and only while due at the given time.
	ok, err := s.ClaimScheduleRun(ctx, "sch_every", *at(5), at(95), at(6), true)
	must(err)
	if !ok {
		t.Fatal("first claim refused")
	}
	if ok, _ := s.ClaimScheduleRun(ctx, "sch_every", *at(5), at(95), at(6), true); ok {
		t.Fatal("second claim of the same run accepted")
	}
	claimed, _ := s.GetSchedule(ctx, "sch_every")
	if !claimed.NextRunAt.Equal(*at(95)) || !claimed.LastFiredAt.Equal(*at(6)) || !claimed.Enabled {
		t.Fatalf("claimed schedule = %+v", claimed)
	}
	// A skipped run keeps the last firing; a one-shot disables itself.
	must2 := func(ok bool, err error) {
		t.Helper()
		must(err)
		if !ok {
			t.Fatal("claim refused")
		}
	}
	must2(s.ClaimScheduleRun(ctx, "sch_every", *at(95), at(185), nil, true))
	must2(s.ClaimScheduleRun(ctx, "sch_once", *at(30), nil, at(31), false))
	if c, _ := s.GetSchedule(ctx, "sch_every"); !c.LastFiredAt.Equal(*at(6)) || !c.NextRunAt.Equal(*at(185)) {
		t.Fatalf("skipped run = %+v", c)
	}
	if c, _ := s.GetSchedule(ctx, "sch_once"); c.Enabled || c.NextRunAt != nil || !c.LastFiredAt.Equal(*at(31)) {
		t.Fatalf("fired one-shot = %+v", c)
	}
	if ok, _ := s.ClaimScheduleRun(ctx, "sch_off", *at(0), nil, nil, false); ok {
		t.Fatal("claimed a disabled schedule")
	}

	got.Enabled, got.NextRunAt, got.LastFiredAt, got.Labels, got.Payload = false, nil, at(10), nil, nil
	got.CronExpr, got.Interval, got.Name = "", time.Minute, "renamed"
	must(s.UpdateSchedule(ctx, got))
	again, err := s.GetSchedule(ctx, "sch_cron")
	must(err)
	if again.Enabled || again.NextRunAt != nil || again.LastFiredAt == nil || !again.LastFiredAt.Equal(*at(10)) ||
		again.Labels != nil || again.Payload != nil || again.Interval != time.Minute || again.CronExpr != "" || again.Name != "renamed" ||
		!again.CreatedAt.Equal(got.CreatedAt) {
		t.Fatalf("updated schedule = %+v", again)
	}
	if err := s.UpdateSchedule(ctx, &domain.Schedule{ID: "sch_none"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("update missing: %v", err)
	}
	must(s.DeleteSchedule(ctx, "sch_off"))
	if err := s.DeleteSchedule(ctx, "sch_off"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("delete missing: %v", err)
	}

	// Wakes.
	now := time.Now().UTC()
	wake := func(id, agent, schedule string) *domain.AgentWake {
		return &domain.AgentWake{WakeID: id, AgentID: agent, ScheduleID: schedule, Name: "n", Reason: domain.WakeReasonSchedule,
			Prompt: "p", FiredAt: now, ExpiresAt: now.Add(time.Hour), Labels: map[string]string{"x": "y"}, Context: json.RawMessage(`{"c":true}`)}
	}
	w1 := wake("wak_1", "agent-a", "sch_cron")
	must(s.EnqueueAgentWake(ctx, w1, true))
	if w1.Seq <= 0 || w1.CreatedAt.IsZero() {
		t.Fatalf("enqueued wake = %+v", w1)
	}
	w2 := wake("wak_2", "agent-a", "")
	w2.Reason, w2.Prompt = domain.WakeReasonMention, ""
	must(s.EnqueueAgentWake(ctx, w2, true))
	w3 := wake("wak_3", "agent-b", "sch_every")
	must(s.EnqueueAgentWake(ctx, w3, true))
	if !(w1.Seq < w2.Seq && w2.Seq < w3.Seq) {
		t.Fatalf("seqs not increasing: %d %d %d", w1.Seq, w2.Seq, w3.Seq)
	}
	if err := s.EnqueueAgentWake(ctx, wake("wak_1", "agent-a", ""), false); !errors.Is(err, domain.ErrAlreadyExists) {
		t.Fatalf("duplicate wake id: %v", err)
	}

	wakeIDs := func(list []*domain.AgentWake) []string {
		out := []string{}
		for _, w := range list {
			out = append(out, w.WakeID)
		}
		return out
	}
	pending, err := s.ListPendingAgentWakes(ctx, "agent-a", 0, now)
	must(err)
	if !reflect.DeepEqual(wakeIDs(pending), []string{"wak_1", "wak_2"}) {
		t.Fatalf("pending = %v", wakeIDs(pending))
	}
	p := pending[0]
	if p.Prompt != "p" || p.Reason != domain.WakeReasonSchedule || p.ScheduleID != "sch_cron" || string(p.Context) != `{"c":true}` ||
		!reflect.DeepEqual(p.Labels, map[string]string{"x": "y"}) || p.AckedAt != nil || !domain.SameTimestamp(p.FiredAt, now) {
		t.Fatalf("pending wake = %+v", p)
	}
	if after, _ := s.ListPendingAgentWakes(ctx, "agent-a", w1.Seq, now); !reflect.DeepEqual(wakeIDs(after), []string{"wak_2"}) {
		t.Fatalf("pending after wak_1 = %v", wakeIDs(after))
	}

	// A new wake of the same schedule replaces the pending one.
	w4 := wake("wak_4", "agent-a", "sch_cron")
	must(s.EnqueueAgentWake(ctx, w4, true))
	if pending, _ := s.ListPendingAgentWakes(ctx, "agent-a", 0, now); !reflect.DeepEqual(wakeIDs(pending), []string{"wak_2", "wak_4"}) {
		t.Fatalf("pending after coalescing = %v", wakeIDs(pending))
	}
	if old, err := s.GetAgentWake(ctx, "wak_1"); err != nil || old.AckedAt == nil {
		t.Fatalf("superseded wake = %+v, %v", old, err)
	}
	// Without supersede, both stay.
	must(s.EnqueueAgentWake(ctx, wake("wak_5", "agent-b", "sch_every"), false))
	if pending, _ := s.ListPendingAgentWakes(ctx, "agent-b", 0, now); !reflect.DeepEqual(wakeIDs(pending), []string{"wak_3", "wak_5"}) {
		t.Fatalf("pending without supersede = %v", wakeIDs(pending))
	}

	// Ack is idempotent.
	acked, err := s.AckAgentWake(ctx, "wak_2", now)
	must(err)
	if acked.AckedAt == nil || !domain.SameTimestamp(*acked.AckedAt, now) {
		t.Fatalf("acked wake = %+v", acked)
	}
	again2, err := s.AckAgentWake(ctx, "wak_2", now.Add(time.Minute))
	must(err)
	if !again2.AckedAt.Equal(*acked.AckedAt) {
		t.Fatalf("second ack moved acked_at: %v -> %v", acked.AckedAt, again2.AckedAt)
	}
	if _, err := s.AckAgentWake(ctx, "wak_none", now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("ack missing: %v", err)
	}

	// Expired wakes are not pending, and purging deletes them and old acks.
	short := wake("wak_6", "agent-c", "")
	short.ExpiresAt = now.Add(time.Second)
	must(s.EnqueueAgentWake(ctx, short, false))
	if pending, _ := s.ListPendingAgentWakes(ctx, "agent-c", 0, now.Add(2*time.Second)); len(pending) != 0 {
		t.Fatalf("expired wake still pending: %v", wakeIDs(pending))
	}
	n, err := s.PurgeAgentWakes(ctx, now.Add(2*time.Second), now.Add(time.Second))
	must(err)
	// wak_6 expired; wak_1 (superseded) and wak_2 were acknowledged at now.
	if n != 3 {
		t.Fatalf("purged %d wakes, want 3", n)
	}
	for _, id := range []string{"wak_1", "wak_2", "wak_6"} {
		if _, err := s.GetAgentWake(ctx, id); !errors.Is(err, domain.ErrNotFound) {
			t.Errorf("%s survived the purge: %v", id, err)
		}
	}
	for _, id := range []string{"wak_3", "wak_4", "wak_5"} {
		if _, err := s.GetAgentWake(ctx, id); err != nil {
			t.Errorf("%s was purged: %v", id, err)
		}
	}
}
