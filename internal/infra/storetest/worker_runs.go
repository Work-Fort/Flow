// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

func seedWorkerRuns(t *testing.T, s domain.Store) {
	t.Helper()
	ctx := t.Context()
	if err := s.CreateTemplate(ctx, &domain.WorkflowTemplate{
		ID: "tpl", Name: "t", Version: 1,
		Steps: []domain.Step{
			{ID: "stp_triage", TemplateID: "tpl", Key: "triage", Name: "T", Type: domain.StepTypeTask},
			{ID: "stp_work", TemplateID: "tpl", Key: "work", Name: "W", Type: domain.StepTypeTask, Position: 1},
			{ID: "stp_done", TemplateID: "tpl", Key: "done", Name: "D", Type: domain.StepTypeTask, Position: 2},
		},
		Transitions: []domain.Transition{
			{ID: "trn_done", TemplateID: "tpl", Key: "finish", Name: "F", FromStepID: "stp_work", ToStepID: "stp_done"},
			{ID: "trn_back", TemplateID: "tpl", Key: "back", Name: "B", FromStepID: "stp_work", ToStepID: "stp_triage"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins", TemplateID: "tpl", TemplateVersion: 1, TeamID: "t", Name: "i"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"wi_1", "wi_2"} {
		if err := s.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: "ins", Title: id, CurrentStepID: "stp_work"}); err != nil {
			t.Fatal(err)
		}
	}
}

// describeRuns returns one line per run, with times as seconds since start.
func describeRuns(t *testing.T, s domain.Store, itemID string, start time.Time) []string {
	t.Helper()
	runs, err := s.ListWorkerRuns(t.Context(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range runs {
		ended, code := "-", "-"
		if r.EndedAt != nil {
			ended = fmt.Sprint(r.EndedAt.Sub(start).Seconds())
		}
		if r.ExitCode != nil {
			code = fmt.Sprint(*r.ExitCode)
		}
		out = append(out, fmt.Sprintf("%s %s %s vm=%s model=%s %v..%s %s by=%s trn=%s exit=%s reason=%s",
			r.ID, r.WorkItemID, r.InstanceID, r.VMID, r.Model, r.SpawnedAt.Sub(start).Seconds(), ended, r.Outcome, r.EndedBy, r.TransitionID, code, r.Reason))
	}
	return out
}

func wantRuns(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("runs = %q\nwant   %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("run %d = %q\nwant    %q", i, got[i], want[i])
		}
	}
}

// RunWorkerRuns runs the WorkerRunStore contract tests.
func RunWorkerRuns(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), t.Context()
	seedWorkerRuns(t, s)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := func(sec int) *time.Time { v := start.Add(time.Duration(sec) * time.Second); return &v }
	add := func(id, item string, sec int) {
		t.Helper()
		if err := s.AddWorkerRun(ctx, &domain.WorkerRun{ID: id, WorkItemID: item, InstanceID: "ins", VMID: "vm_" + id, Model: "m", SpawnedAt: *at(sec)}); err != nil {
			t.Fatal(err)
		}
	}
	end := func(e domain.WorkerRunEnd) {
		t.Helper()
		if err := s.EndWorkerRun(ctx, "wi_1", e); err != nil {
			t.Fatal(err)
		}
	}
	wantRuns(t, describeRuns(t, s, "wi_1", start))
	end(domain.WorkerRunEnd{Outcome: domain.WorkerRunStopped, EndedAt: at(0)}) // nothing to end

	add("ae_1", "wi_1", 0)
	add("ae_other", "wi_2", 1)
	code := 3
	end(domain.WorkerRunEnd{Outcome: domain.WorkerRunCrashed, EndedAt: at(60), ExitCode: &code, Reason: "oom"})
	end(domain.WorkerRunEnd{Outcome: domain.WorkerRunStopped, EndedAt: at(70), EndedBy: "late"}) // the first end counts
	add("ae_2", "wi_1", 100)
	add("ae_3", "wi_1", 200) // the end of ae_2 was never recorded
	end(domain.WorkerRunEnd{Outcome: domain.WorkerRunHandedIn, EndedAt: at(260), TransitionID: "trn_done"})
	add("ae_4", "wi_1", 300)
	wantRuns(t, describeRuns(t, s, "wi_1", start),
		"ae_1 wi_1 ins vm=vm_ae_1 model=m 0..60 crashed by= trn= exit=3 reason=oom",
		"ae_2 wi_1 ins vm=vm_ae_2 model=m 100..200 unknown by= trn= exit=- reason=",
		"ae_3 wi_1 ins vm=vm_ae_3 model=m 200..260 handed_in by= trn=trn_done exit=- reason=",
		"ae_4 wi_1 ins vm=vm_ae_4 model=m 300..- running by= trn= exit=- reason=")
	wantRuns(t, describeRuns(t, s, "wi_2", start), "ae_other wi_2 ins vm=vm_ae_other model=m 1..- running by= trn= exit=- reason=")

	// A pending run keeps its first project, team and time until it starts.
	put := func(id, vm, project string, sec int, o domain.WorkerRunOutcome) {
		t.Helper()
		r := &domain.WorkerRun{ID: id, WorkItemID: "wi_2", InstanceID: "ins", ProjectID: project, TeamID: "t_" + project, VMID: vm, Model: "m" + vm,
			SpawnedAt: *at(sec), WorkerRunEnd: domain.WorkerRunEnd{Outcome: o}}
		if err := s.AddWorkerRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		if r.ProjectID != "p1" || r.TeamID != "t_p1" {
			t.Errorf("run %s is of %s and %s, want p1 and t_p1", id, r.ProjectID, r.TeamID)
		}
	}
	other := "ae_other wi_2 ins vm=vm_ae_other model=m 1..400 unknown by= trn= exit=- reason="
	put("run_p", "", "p1", 400, domain.WorkerRunPending)
	put("run_p", "", "p2", 410, domain.WorkerRunPending)
	wantRuns(t, describeRuns(t, s, "wi_2", start), other, "run_p wi_2 ins vm= model=m 400..- pending by= trn= exit=- reason=")
	put("run_p", "1", "p2", 420, domain.WorkerRunRunning)
	wantRuns(t, describeRuns(t, s, "wi_2", start), other, "run_p wi_2 ins vm=1 model=m1 420..- running by= trn= exit=- reason=")
	put("run_p", "", "p2", 430, domain.WorkerRunPending) // does not take the start back
	// One that has ended stays so, but gets to know its VM.
	put("run_q", "", "p1", 500, domain.WorkerRunPending)
	if err := s.EndWorkerRun(ctx, "wi_2", domain.WorkerRunEnd{Outcome: domain.WorkerRunStopped, EndedAt: at(510)}); err != nil {
		t.Fatal(err)
	}
	put("run_q", "2", "p2", 520, domain.WorkerRunRunning)
	wantRuns(t, describeRuns(t, s, "wi_2", start), other, "run_p wi_2 ins vm=1 model=m1 420..500 unknown by= trn= exit=- reason=",
		"run_q wi_2 ins vm=2 model=m2 500..510 stopped by= trn= exit=- reason=")

	if err := s.EndWorkerRun(ctx, "wi_1", domain.WorkerRunEnd{Outcome: domain.WorkerRunStopped}); !errors.Is(err, domain.ErrValidation) {
		t.Errorf("end without a time: %v", err)
	}
	if err := s.AddWorkerRun(ctx, &domain.WorkerRun{ID: "ae_x", WorkItemID: "wi_none", InstanceID: "ins", SpawnedAt: start}); err == nil {
		t.Error("stored a run of an item that does not exist")
	}
}

// RunWorkerRunMigration checks that migration 061 reads the earlier runs from
// the audit events. open opens the store, migrating it; db is the same database.
func RunWorkerRunMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	s := open(t)
	seedWorkerRuns(t, s)
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for i, e := range []struct {
		typ     domain.AuditEventType
		payload string
	}{
		{domain.AuditEventWorkerSpawnQueued, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1","vm_id":"vm1","model":"m1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_2"}`}, // still running
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_gone"}`},
		{domain.AuditEventWorkerTeardownFailed, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerTornDown, `{"work_item_id":"wi_1","transition_id":"trn_done"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerExited, `{"work_item_id":"wi_1","exit_code":3,"exit_reason":"oom","log_tail":"boom"}`},
		{domain.AuditEventWorkerTornDown, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerExited, `{"work_item_id":"wi_1","exit_code":1,"log_tail":"x\nadjutant-acp: worker: worker timeout (45m0s) exceeded; work item wi_1 was NOT handed in\n"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerReaped, `{"work_item_id":"wi_1","exit_reason":"max_duration"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerRestarted, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerTornDown, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerStopped, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerTornDown, `{"work_item_id":"wi_1","transition_id":"trn_back"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerSpawned, `{"work_item_id":"wi_1"}`},
		{domain.AuditEventWorkerTornDown, `{"work_item_id":"wi_1"}`},
	} {
		ev := &domain.AuditEvent{ID: fmt.Sprintf("ae_%02d", i), Type: e.typ, AgentID: "op", WorkflowID: "ins", OccurredAt: start.Add(time.Duration(i) * time.Second), Payload: []byte(e.payload)}
		if err := s.RecordAuditEvent(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range append(slices.Clone(forgetSince063), `DROP TABLE worker_runs`, `ALTER TABLE worker_spawn_queue DROP COLUMN readmitted_candidates`, `DELETE FROM goose_db_version WHERE version_id >= 61`) {
		if _, err := db.Exec(UndoSQL(db, q)); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	s = open(t)
	wantRuns(t, describeRuns(t, s, "wi_1", start),
		"ae_01 wi_1 ins vm=vm1 model=m1 1..5 handed_in by= trn=trn_done exit=- reason=",
		"ae_06 wi_1 ins vm= model= 6..7 crashed by= trn= exit=3 reason=oom",
		"ae_09 wi_1 ins vm= model= 9..10 timeout by= trn= exit=1 reason=",
		"ae_11 wi_1 ins vm= model= 11..12 timeout by= trn= exit=- reason=max_duration",
		"ae_13 wi_1 ins vm= model= 13..14 stopped by=op trn= exit=- reason=restarted",
		"ae_16 wi_1 ins vm= model= 16..17 stopped by=op trn= exit=- reason=",
		"ae_18 wi_1 ins vm= model= 18..19 withdrawn by= trn=trn_back exit=- reason=",
		"ae_20 wi_1 ins vm= model= 20..21 unknown by= trn= exit=- reason=",
		"ae_21 wi_1 ins vm= model= 21..22 unknown by= trn= exit=- reason=")
	wantRuns(t, describeRuns(t, s, "wi_2", start), "ae_02 wi_2 ins vm= model= 2..- running by= trn= exit=- reason=")
	// A run that was going on during the upgrade can still be ended.
	at := start.Add(time.Minute)
	if err := s.EndWorkerRun(t.Context(), "wi_2", domain.WorkerRunEnd{Outcome: domain.WorkerRunHandedIn, EndedAt: &at}); err != nil {
		t.Fatal(err)
	}
	wantRuns(t, describeRuns(t, s, "wi_2", start), "ae_02 wi_2 ins vm= model= 2..60 handed_in by= trn= exit=- reason=")
}

// RunWorkerRunAttribution checks that a run keeps the project and team it was
// stored with, and a requested start its run ID.
func RunWorkerRunAttribution(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), t.Context()
	seedWorkerRuns(t, s)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.AddWorkerRun(ctx, &domain.WorkerRun{ID: "run_1", WorkItemID: "wi_1", InstanceID: "ins", ProjectID: "prj", TeamID: "t", SpawnedAt: now}); err != nil {
		t.Fatal(err)
	}
	inst, err := s.GetInstance(ctx, "ins")
	if err != nil {
		t.Fatal(err)
	}
	inst.Move = &domain.InstanceMove{FromTeamID: "t", TeamID: "t2"}
	if err := s.UpdateInstance(ctx, inst); err != nil {
		t.Fatal(err)
	}
	if err := s.EndWorkerRun(ctx, "wi_1", domain.WorkerRunEnd{Outcome: domain.WorkerRunHandedIn, EndedAt: &now}); err != nil {
		t.Fatal(err)
	}
	if runs, err := s.ListWorkerRuns(ctx, "wi_1"); err != nil || len(runs) != 1 || runs[0].ProjectID != "prj" || runs[0].TeamID != "t" {
		t.Errorf("runs = %+v, %v; want prj and t", runs, err)
	}

	q := &domain.QueuedSpawn{WorkItemID: "wi_1", InstanceID: "ins", Token: "t1", RunID: "run_2", QueuedAt: now, NextRetryAt: now}
	check := func(want string) {
		t.Helper()
		got, err := s.GetQueuedSpawn(ctx, "wi_1")
		list, lerr := s.ListQueuedSpawns(ctx)
		if err != nil || lerr != nil || len(list) != 1 || got.RunID != want || list[0].RunID != want {
			t.Errorf("start = %+v, %v; list %v, %v; want run %s", got, err, list, lerr, want)
		}
	}
	for _, id := range []string{"run_2", "run_3"} { // the second replaces the first
		q.RunID = id
		if err := s.PutQueuedSpawn(ctx, q); err != nil {
			t.Fatal(err)
		}
		check(id)
	}
	q.RunID = "run_4"
	if err := s.UpdateQueuedSpawn(ctx, q); err != nil {
		t.Fatal(err)
	}
	check("run_4")
}

// RunWorkerRunNode checks that a run keeps the node it was given, before and with
// its start.
func RunWorkerRunNode(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), t.Context()
	seedWorkerRuns(t, s)
	want := func(nodes ...string) {
		t.Helper()
		runs, err := s.ListWorkerRuns(ctx, "wi_1")
		var got []string
		for _, r := range runs {
			got = append(got, r.NodeURL)
		}
		if err != nil || !slices.Equal(got, nodes) {
			t.Errorf("nodes = %q, %v; want %q", got, err, nodes)
		}
	}
	add := func(id, node string, sec int, o domain.WorkerRunOutcome) {
		t.Helper()
		if err := s.AddWorkerRun(ctx, &domain.WorkerRun{ID: id, WorkItemID: "wi_1", InstanceID: "ins", NodeURL: node,
			SpawnedAt: time.Date(2026, 12, 1, 10, 0, sec, 0, time.UTC), WorkerRunEnd: domain.WorkerRunEnd{Outcome: o}}); err != nil {
			t.Fatal(err)
		}
	}
	add("run_1", "", 0, domain.WorkerRunPending)
	want("")
	if err := s.SetWorkerRunNode(ctx, "run_1", "http://a"); err != nil {
		t.Fatal(err)
	}
	want("http://a")
	add("run_1", "", 1, domain.WorkerRunPending) // tried again
	want("http://a")
	add("run_1", "http://b", 2, domain.WorkerRunRunning)
	want("http://b")
	add("run_2", "http://c", 3, domain.WorkerRunRunning)
	want("http://b", "http://c")
	if err := s.SetWorkerRunNode(ctx, "run_none", "http://a"); err != nil {
		t.Errorf("unknown run: %v", err)
	}
}

// RunWorkerRunNodeMigration takes migration 079 back with the down part of its own
// file and applies it again: runs survive both, without a node.
func RunWorkerRunNodeMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	s := open(t)
	seedWorkerRuns(t, s)
	if err := s.AddWorkerRun(t.Context(), &domain.WorkerRun{ID: "run_1", WorkItemID: "wi_1", InstanceID: "ins", VMID: "vm", NodeURL: "http://a", SpawnedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile("migrations/079_worker_run_node.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, down, ok := strings.Cut(string(file), "-- +goose Down")
	if !ok {
		t.Fatal("migration 079 has no down part")
	}
	if _, err := db.Exec(undoAll(db, slices.Concat(forget094, forget093, forget092, forget091, forget090, forget089, forget088, forget087, forget085, forget084, forget083, forget081, forget080)) + ";" + down + `; DELETE FROM goose_db_version WHERE version_id >= 79`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT node_url FROM worker_runs`); err == nil {
		t.Error("the down migration left worker_runs.node_url")
	}
	s = open(t)
	if runs, err := s.ListWorkerRuns(t.Context(), "wi_1"); err != nil || len(runs) != 1 || runs[0].VMID != "vm" || runs[0].NodeURL != "" {
		t.Errorf("runs = %+v, %v; want run_1 without a node", runs, err)
	}
}

// RunWorkerRunAttributionMigration takes migration 072 back with the down part of
// its own file and applies it again: runs survive both, without an attribution.
func RunWorkerRunAttributionMigration(t *testing.T, db *sql.DB, open func(t *testing.T) domain.Store) {
	s := open(t)
	seedWorkerRuns(t, s)
	if err := s.AddWorkerRun(t.Context(), &domain.WorkerRun{ID: "run_1", WorkItemID: "wi_1", InstanceID: "ins", ProjectID: "prj", TeamID: "t", SpawnedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile("migrations/072_worker_run_attribution.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, down, ok := strings.Cut(string(file), "-- +goose Down")
	if !ok {
		t.Fatal("migration 072 has no down part")
	}
	if _, err := db.Exec(undoAll(db, slices.Concat(forget094, forget093, forget092, forget091, forget090, forget089, forget088, forget087, forget085, forget084, forget083, forget081, forget080, forget079, forget078, forget077, forget076, forget075, forget074, forget073)) + ";" + down + `; DELETE FROM goose_db_version WHERE version_id >= 72`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`SELECT project_id FROM worker_runs`); err == nil {
		t.Error("the down migration left worker_runs.project_id")
	}
	s = open(t)
	if runs, err := s.ListWorkerRuns(t.Context(), "wi_1"); err != nil || len(runs) != 1 || runs[0].ID != "run_1" || runs[0].ProjectID+runs[0].TeamID != "" {
		t.Errorf("runs = %+v, %v; want run_1 without a project and team", runs, err)
	}
}
