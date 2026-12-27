// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunRuleRuns runs the RuleRunStore contract tests and checks that instance
// rules and accepts_items_from round-trip.
func RunRuleRuns(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetRuleRun(ctx, "ins_1", "r", "ev1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("get missing run: %v", err)
	}
	r := &domain.RuleRun{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1", Trigger: domain.TriggerItemCreated, Depth: 2}
	if ok, err := s.ClaimRuleRun(ctx, r, nil); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	for _, again := range []*domain.RuleRun{
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1", Trigger: "schedule"},
	} {
		if ok, err := s.ClaimRuleRun(ctx, again, nil); err != nil || ok {
			t.Fatalf("second claim = %v, %v", ok, err)
		}
	}
	// Other rules, instances and events are separate runs.
	for _, other := range []*domain.RuleRun{
		{InstanceID: "ins_2", RuleKey: "r", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r2", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev2"},
	} {
		if ok, err := s.ClaimRuleRun(ctx, other, nil); err != nil || !ok {
			t.Fatalf("claim %+v = %v, %v", other, ok, err)
		}
	}
	got, err := s.GetRuleRun(ctx, "ins_1", "r", "ev1")
	if err != nil || got.Status != domain.RuleRunPending || got.Trigger != domain.TriggerItemCreated || got.Depth != 2 || got.CreatedAt.IsZero() {
		t.Fatalf("pending run = %+v, %v", got, err)
	}
	r.Status, r.Attempts, r.Error, r.ItemIDs = domain.RuleRunFailed, 3, "target not found", []string{"wi_a", "wi_b"}
	if err := s.FinishRuleRun(ctx, r); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetRuleRun(ctx, "ins_1", "r", "ev1")
	if err != nil || got.Status != domain.RuleRunFailed || got.Attempts != 3 || got.Error != "target not found" || !slices.Equal(got.ItemIDs, []string{"wi_a", "wi_b"}) {
		t.Fatalf("finished run = %+v, %v", got, err)
	}
	if ok, err := s.ClaimRuleRun(ctx, &domain.RuleRun{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1"}, nil); err != nil || ok {
		t.Fatalf("claim after finish = %v, %v", ok, err)
	}
	if err := s.FinishRuleRun(ctx, &domain.RuleRun{InstanceID: "ins_9", RuleKey: "r", EventID: "x", Status: domain.RuleRunSucceeded}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("finish unknown run: %v", err)
	}
	// A finished run can be restarted, once per time it was read.
	r.Status, r.Error, r.Warnings = domain.RuleRunSucceeded, "", []string{"not posted"}
	r.State = &domain.RuleRunState{Fields: []byte(`{"number":12345678}`), ItemID: "wi_s", Chain: []string{"ins_0/x"},
		Done: []domain.RuleRunAction{{Index: 1, Action: domain.RuleAction{Post: &domain.RulePost{Text: "hi"}}, CreatedID: "wi_a"}}}
	must(t, s.FinishRuleRun(ctx, r))
	if _, err := s.GetRuleRunByID(ctx, "ins_2", r.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("run of another instance: %v", err)
	}
	got, err = s.GetRuleRunByID(ctx, "ins_1", r.ID)
	if err != nil || r.ID == "" || !got.Retryable() || !slices.Equal(got.Warnings, r.Warnings) || !reflect.DeepEqual(got.State, r.State) {
		t.Fatalf("run by ID = %+v, %v", got, err)
	}
	stale := *got
	if ok, err := s.RestartRuleRun(ctx, got); err != nil || !ok {
		t.Fatalf("restart = %v, %v", ok, err)
	}
	if ok, err := s.RestartRuleRun(ctx, &stale); err != nil || ok {
		t.Fatalf("second restart = %v, %v", ok, err)
	}
	got, err = s.GetRuleRunByID(ctx, "ins_1", r.ID)
	if err != nil || got.Status != domain.RuleRunPending || got.Retries != 1 || len(got.Warnings) != 0 || len(got.ItemIDs) != 2 || got.Retryable() || got.State == nil {
		t.Fatalf("restarted run = %+v, %v", got, err)
	}
	runs, err := s.ListRuleRuns(ctx, "ins_1", 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf("list = %d, %v", len(runs), err)
	}

	// Cooldowns: a rule fires for a subject at most once per cooldown. Each
	// claim is of its own event unless it names one.
	t0 := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	claimFor := func(rule, subject, event string, at time.Duration, want bool) {
		t.Helper()
		run := &domain.RuleRun{InstanceID: "ins_cd", RuleKey: rule, EventID: event}
		cd := &domain.RuleCooldown{Subject: subject, Now: t0.Add(at), Period: 6 * time.Hour}
		_, before := s.GetRuleRun(ctx, "ins_cd", rule, event)
		if ok, err := s.ClaimRuleRun(ctx, run, cd); err != nil || ok != want {
			t.Fatalf("claim %s/%s of %s at %s = %v, %v; want %v", rule, subject, event, at, ok, err, want)
		}
		// A refused claim of a new event leaves no run.
		if _, err := s.GetRuleRun(ctx, "ins_cd", rule, event); !want && errors.Is(before, domain.ErrNotFound) && !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("refused claim of %s left a run: %v", event, err)
		}
	}
	claimFor("r", "wi_a", "a1", 0, true)
	claimFor("r", "wi_a", "a2", 6*time.Hour-time.Minute, false)
	claimFor("r", "wi_b", "b1", time.Minute, true)
	claimFor("r2", "wi_a", "a1", time.Minute, true)
	claimFor("r", "", "none", 0, true)
	// The refused claim did not move the cooldown, and its event can still
	// fire; the granted one moved it.
	claimFor("r", "wi_a", "a2", 6*time.Hour, true)
	claimFor("r", "wi_a", "a3", 12*time.Hour-time.Minute, false)

	// A sweep sends the same event again and again: once handled, it never
	// touches the cooldown, so a new exit is not held back by it.
	claimFor("worker_exited", "wi_w", "exit-0:00", 0, true)
	claimFor("worker_exited", "wi_w", "exit-0:00", 6*time.Hour+15*time.Minute, false)
	claimFor("worker_exited", "wi_w", "exit-6:30", 6*time.Hour+30*time.Minute, true)

	// Of concurrent events for one subject, one fires.
	var wg sync.WaitGroup
	var fired atomic.Int32
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := s.ClaimRuleRun(ctx, &domain.RuleRun{InstanceID: "ins_cd", RuleKey: "race", EventID: fmt.Sprint("ev", i)},
				&domain.RuleCooldown{Subject: "wi_a", Now: t0, Period: time.Hour})
			if err != nil {
				t.Errorf("concurrent claim: %v", err)
			}
			if ok {
				fired.Add(1)
			}
		}()
	}
	wg.Wait()
	if fired.Load() != 1 {
		t.Errorf("%d concurrent events fired within one cooldown, want 1", fired.Load())
	}

	// Instance rules and accepts_items_from round-trip; nil leaves them.
	must(t, s.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl_r", Name: "t", Version: 1,
		Steps: []domain.Step{{ID: "stp_r", TemplateID: "tpl_r", Key: "k", Name: "S", Type: domain.StepTypeTask}}}))
	rules := []domain.InstanceRule{{Key: "queue", On: domain.TriggerReleaseReady, When: `tag.glob("v*")`, Vars: map[string]string{"tool": "flow"},
		Do: []domain.RuleAction{{CreateItem: &domain.RuleCreateItem{Instance: "infra", Title: "Update {{tool}}"}}, {Post: &domain.RulePost{Text: "hi"}, Optional: true}}}}
	inst := &domain.WorkflowInstance{ID: "ins_r", TemplateID: "tpl_r", TemplateVersion: 1, TeamID: "t", Name: "r", Rules: rules, AcceptsItemsFrom: []string{"a", "b"}}
	must(t, s.CreateInstance(ctx, inst))
	check := func(what string, wantRules []domain.InstanceRule, wantAccepts []string) {
		t.Helper()
		got, err := s.GetInstance(ctx, "ins_r")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Rules, wantRules) || !slices.Equal(got.AcceptsItemsFrom, wantAccepts) {
			t.Errorf("%s: rules %+v accepts %v, want %+v %v", what, got.Rules, got.AcceptsItemsFrom, wantRules, wantAccepts)
		}
		list, err := s.ListInstances(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range list {
			if l.ID == "ins_r" && (!reflect.DeepEqual(l.Rules, wantRules) || !slices.Equal(l.AcceptsItemsFrom, wantAccepts)) {
				t.Errorf("%s: listed rules %+v accepts %v", what, l.Rules, l.AcceptsItemsFrom)
			}
		}
	}
	check("created", rules, []string{"a", "b"})
	upd, _ := s.GetInstance(ctx, "ins_r")
	upd.Rules, upd.AcceptsItemsFrom, upd.Name = nil, nil, "renamed"
	must(t, s.UpdateInstance(ctx, upd))
	check("nil leaves them", rules, []string{"a", "b"})
	upd.Rules, upd.AcceptsItemsFrom = []domain.InstanceRule{}, []string{}
	must(t, s.UpdateInstance(ctx, upd))
	check("empty removes them", nil, nil)

	// The lead round-trips, in lists too, and can be removed.
	for _, lead := range []string{"agent-lead", ""} {
		upd.Lead = lead
		must(t, s.UpdateInstance(ctx, upd))
		got, err := s.GetInstance(ctx, "ins_r")
		must(t, err)
		list, err := s.ListInstances(ctx, "t")
		must(t, err)
		if got.Lead != lead || len(list) != 1 || list[0].Lead != lead {
			t.Errorf("lead = %q, listed %+v, want %q", got.Lead, list, lead)
		}
	}
	must(t, s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_led", TemplateID: "tpl_r", TemplateVersion: 1, TeamID: "t", Name: "led", Lead: "agent-lead"}))
	if got, err := s.GetInstance(ctx, "ins_led"); err != nil || got.Lead != "agent-lead" {
		t.Errorf("created lead = %+v, %v", got, err)
	}
}

// RunRuleRunMigration checks migration 031: release hook deliveries become
// runs of the release_hook rule. db is a migrated database;
// postgres selects $n placeholders; reopen opens it again, migrating.
func RunRuleRunMigration(t *testing.T, db *sql.DB, postgres bool, reopen func(t *testing.T) domain.Store) {
	ctx := context.Background()
	for _, q := range append(slices.Clone(ForgetMilestones[:len(forget068)+len(forget066)+75]), `DELETE FROM goose_db_version WHERE version_id >= 31`) {
		if _, err := db.Exec(UndoSQL(db, q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, d := range []struct{ inst, ev, status string }{{"ins_1", "ev1", "queued"}, {"ins_1", "ev2", "failed"}, {"ins_2", "ev1", "pending"}} {
		q := `INSERT INTO release_hook_deliveries (instance_id, event_id, tool, tag, status, attempts, error, created_at, updated_at) VALUES (?, ?, 'flow', 'v1', ?, 1, '', ?, ?)`
		if postgres {
			q = `INSERT INTO release_hook_deliveries (instance_id, event_id, tool, tag, status, attempts, error, created_at, updated_at) VALUES ($1, $2, 'flow', 'v1', $3, 1, '', $4, $5)`
		}
		if _, err := db.ExecContext(ctx, q,
			d.inst, d.ev, d.status, at, at); err != nil {
			t.Fatal(err)
		}
	}
	again := reopen(t)
	for _, want := range []struct{ inst, ev, status string }{{"ins_1", "ev1", domain.RuleRunSucceeded}, {"ins_1", "ev2", domain.RuleRunFailed}, {"ins_2", "ev1", domain.RuleRunPending}} {
		r, err := again.GetRuleRun(ctx, want.inst, "release_hook", want.ev)
		if err != nil || r.Status != want.status || r.Trigger != domain.TriggerReleaseReady || r.Attempts != 1 || len(r.ID) != 20 || r.State != nil {
			t.Errorf("%s/%s after migration = %+v, %v", want.inst, want.ev, r, err)
		}
		if ok, err := again.ClaimRuleRun(ctx, &domain.RuleRun{InstanceID: want.inst, RuleKey: "release_hook", EventID: want.ev}, nil); err != nil || ok {
			t.Errorf("%s/%s claimed again after migration: %v, %v", want.inst, want.ev, ok, err)
		}
	}
}
