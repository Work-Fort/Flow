// SPDX-License-Identifier: Apache-2.0
package metrics_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/liveness"
	"github.com/Work-Fort/Flow/internal/metrics"
)

func scrape(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape: %d %v %s", resp.StatusCode, err, body)
	}
	return string(body)
}

func wantLines(t *testing.T, body string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains("\n"+body, "\n"+l+"\n") {
			t.Errorf("no line %q", l)
		}
	}
	if t.Failed() {
		for l := range strings.Lines(body) {
			if strings.HasPrefix(l, "flow_") {
				t.Log(strings.TrimSpace(l))
			}
		}
	}
}

func TestMetrics(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.CreateTemplate(ctx, &domain.WorkflowTemplate{ID: "tpl", Name: "tpl", Version: 1, Steps: []domain.Step{
		{ID: "stp_a", TemplateID: "tpl", Key: "triage", Name: "Triage", Type: domain.StepTypeTask, Position: 0},
		{ID: "stp_b", TemplateID: "tpl", Key: "doing", Name: "Doing", Type: domain.StepTypeTask, Position: 1},
	}}); err != nil {
		t.Fatal(err)
	}
	for _, i := range []domain.WorkflowInstance{
		{ID: "ins_1", Key: "app", Name: "Secret project", Status: domain.InstanceStatusActive},
		{ID: "ins_2", Name: "No key", Status: domain.InstanceStatusActive},
		{ID: "ins_3", Key: "old", Name: "Old", Status: domain.InstanceStatusArchived},
	} {
		i.TemplateID, i.TemplateVersion, i.TeamID = "tpl", 1, "team"
		if err := store.CreateInstance(ctx, &i); err != nil {
			t.Fatal(err)
		}
	}
	for id, inst := range map[string]string{"wi_1": "ins_1", "wi_2": "ins_1", "wi_3": "ins_3"} {
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{ID: id, InstanceID: inst, Title: "Secret title", CurrentStepID: "stp_a", Priority: domain.PriorityNormal}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordAuditEvent(ctx, &domain.AuditEvent{Type: domain.AuditEventWorkerSpawned, WorkflowID: "ins_1", Payload: json.RawMessage(`{"work_item_id":"wi_1"}`)}); err != nil {
		t.Fatal(err)
	}

	for id, status := range map[string]domain.WakeStatus{"a": domain.WakeStatusCapacityExceeded, "b": domain.WakeStatusCapacityExceeded, "c": domain.WakeStatusLocked} {
		if err := store.PutPendingWake(ctx, &domain.PendingWake{AgentID: id, ID: id, Status: status}); err != nil {
			t.Fatal(err)
		}
	}

	loops := liveness.NewWithClock(func() time.Time { return time.Unix(1700000000, 0) })
	loops.Add(liveness.Schedules, 2*time.Second, 0)
	loops.Beat(liveness.Schedules)
	loops.Add(liveness.StaleSweep, time.Minute, 0)
	loops.Add(liveness.GitHubSync, 0, 0)

	m := metrics.New(metrics.Config{Version: "v1.2.3", Store: store, Loops: loops})
	m.WorkerExited("ins_1", domain.WorkerExitReason255)
	m.WorkerExited("ins_1", domain.WorkerExitReason255)
	m.WorkerExited("ins_gone", domain.WorkerExitReasonReaped)
	m.RuleRun(domain.RunFailed)
	m.ScheduleRun(domain.RunSucceeded)
	m.NotificationFailed(domain.NotifySharkfin)
	srv := httptest.NewServer(m.Server().Handler)
	defer srv.Close()

	body := scrape(t, srv.URL)
	wantLines(t, body,
		"flow_up 1", "flow_database_up 1",
		`flow_items{instance="app",step="triage"} 2`, `flow_items{instance="app",step="doing"} 0`,
		`flow_items{instance="no-key",step="triage"} 0`,
		`flow_workers_running{instance="app"} 1`, `flow_workers_running{instance="no-key"} 0`,
		`flow_pending_agent_wakes{waiting_for="room"} 2`, `flow_pending_agent_wakes{waiting_for="retry"} 1`,
		`flow_worker_exits_total{instance="app",reason="exit_255"} 2`, `flow_worker_exits_total{instance="app",reason="reaped"} 0`,
		`flow_rule_runs_total{result="failed"} 1`, `flow_rule_runs_total{result="succeeded"} 0`,
		`flow_schedule_runs_total{result="succeeded"} 1`, `flow_schedule_runs_total{result="skipped"} 0`,
		`flow_notifications_failed_total{adapter="sharkfin"} 1`, `flow_notifications_failed_total{adapter="webhook"} 0`,
		`flow_loop_last_tick_timestamp_seconds{loop="schedules"} 1.7e+09`, `flow_loop_last_tick_timestamp_seconds{loop="stale-sweep"} 0`,
		`flow_loop_interval_seconds{loop="schedules"} 2`,
	)
	if !strings.Contains(body, `flow_build_info{goversion="go`) || !strings.Contains(body, `version="v1.2.3"} 1`) {
		t.Error("no build info")
	}
	for _, s := range []string{"Secret", `"old"`, "ins_3", "ins_gone", "github-sync"} {
		if strings.Contains(body, s) {
			t.Errorf("the metrics mention %s", s)
		}
	}

	// A database outage is a metric, not a failed scrape.
	store.Close()
	body = scrape(t, srv.URL)
	wantLines(t, body, "flow_up 1", "flow_database_up 0", `flow_rule_runs_total{result="failed"} 1`)
	if strings.Contains(body, "flow_items{") {
		t.Error("item counts without a database")
	}
}
