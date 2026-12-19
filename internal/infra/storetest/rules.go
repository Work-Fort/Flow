// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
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
	if ok, err := s.ClaimRuleRun(ctx, r); err != nil || !ok {
		t.Fatalf("first claim = %v, %v", ok, err)
	}
	for _, again := range []*domain.RuleRun{
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1", Trigger: "schedule"},
	} {
		if ok, err := s.ClaimRuleRun(ctx, again); err != nil || ok {
			t.Fatalf("second claim = %v, %v", ok, err)
		}
	}
	// Other rules, instances and events are separate runs.
	for _, other := range []*domain.RuleRun{
		{InstanceID: "ins_2", RuleKey: "r", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r2", EventID: "ev1"},
		{InstanceID: "ins_1", RuleKey: "r", EventID: "ev2"},
	} {
		if ok, err := s.ClaimRuleRun(ctx, other); err != nil || !ok {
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
	if ok, err := s.ClaimRuleRun(ctx, &domain.RuleRun{InstanceID: "ins_1", RuleKey: "r", EventID: "ev1"}); err != nil || ok {
		t.Fatalf("claim after finish = %v, %v", ok, err)
	}
	if err := s.FinishRuleRun(ctx, &domain.RuleRun{InstanceID: "ins_9", RuleKey: "r", EventID: "x", Status: domain.RuleRunSucceeded}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("finish unknown run: %v", err)
	}
	runs, err := s.ListRuleRuns(ctx, "ins_1", 10)
	if err != nil || len(runs) != 3 {
		t.Fatalf("list = %d, %v", len(runs), err)
	}

	// Cooldowns: a rule fires for a subject at most once per cooldown.
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	claim := func(rule, subject string, at time.Time, want bool) {
		t.Helper()
		if ok, err := s.ClaimRuleCooldown(ctx, "ins_1", rule, subject, at, time.Hour); err != nil || ok != want {
			t.Fatalf("cooldown %s/%s at %s = %v, %v; want %v", rule, subject, at.Format(time.TimeOnly), ok, err, want)
		}
	}
	claim("r", "wi_a", t0, true)
	claim("r", "wi_a", t0.Add(59*time.Minute), false)
	claim("r", "wi_b", t0.Add(time.Minute), true)
	claim("r2", "wi_a", t0.Add(time.Minute), true)
	claim("r", "", t0, true)
	claim("r", "wi_a", t0.Add(time.Hour), true)
	// The refused claim did not move the cooldown; the granted one did.
	claim("r", "wi_a", t0.Add(119*time.Minute), false)
	claim("r", "wi_a", t0.Add(2*time.Hour), true)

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
}

// RunRuleRunMigration checks migration 031: release hook deliveries become
// runs of the release_hook rule. db is a migrated database;
// postgres selects $n placeholders; reopen opens it again, migrating.
func RunRuleRunMigration(t *testing.T, db *sql.DB, postgres bool, reopen func(t *testing.T) domain.Store) {
	ctx := context.Background()
	for _, q := range append(slices.Clone(ForgetMilestones[:17]), `DELETE FROM goose_db_version WHERE version_id >= 31`) {
		if _, err := db.Exec(q); err != nil {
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
		if err != nil || r.Status != want.status || r.Trigger != domain.TriggerReleaseReady || r.Attempts != 1 {
			t.Errorf("%s/%s after migration = %+v, %v", want.inst, want.ev, r, err)
		}
		if ok, err := again.ClaimRuleRun(ctx, &domain.RuleRun{InstanceID: want.inst, RuleKey: "release_hook", EventID: want.ev}); err != nil || ok {
			t.Errorf("%s/%s claimed again after migration: %v, %v", want.inst, want.ev, ok, err)
		}
	}
}
