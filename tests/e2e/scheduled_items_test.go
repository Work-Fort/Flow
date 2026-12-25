// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

type scheduledItemView struct {
	ID            string          `json:"id"`
	Title         string          `json:"title"`
	CurrentStepID string          `json:"current_step_id"`
	Fields        json.RawMessage `json:"fields"`
}

// TestSchedules_WorkItemsAndTimedWakes covers schedules that create a work
// item per run, a template step's timed_wake armed by a gate approval with
// fields_patch, and schedules bound to an item being cancelled when it closes.
func TestSchedules_WorkItemsAndTimedWakes(t *testing.T) {
	env := harness.NewEnv(t, harness.WithEnvExtraArgs("--schedule-tick-interval=100ms", "--wake-keepalive=500ms"))
	defer env.Cleanup(t)
	token := env.Daemon.SignJWT("e2e-agent-s", "e2e-agent-s", "Agent S", "agent")
	c := harness.NewClient(env.Daemon.BaseURL(), token)

	var tmpl struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "scheduled-items"}, &tmpl)
	expect(t, c, http.StatusOK, "PATCH", "/v1/templates/"+tmpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_si_todo", "key": "todo", "name": "Todo", "type": "task", "position": 0},
			{"id": "stp_si_review", "key": "review", "name": "Review", "type": "gate", "position": 1,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
			{"id": "stp_si_sched", "key": "scheduled", "name": "Scheduled", "type": "task", "position": 2,
				"timed_wake": map[string]any{"at_field": "publish_at", "default_time_utc": "14:00", "prompt": "Publish {{item.title}} now ({{work_item_id}})"}},
			{"id": "stp_si_done", "key": "done", "name": "Done", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": "trn_si_review", "key": "review", "name": "Review", "from_step_id": "stp_si_todo", "to_step_id": "stp_si_review"},
			{"id": "trn_si_ok", "key": "ok", "name": "OK", "from_step_id": "stp_si_review", "to_step_id": "stp_si_sched"},
			{"id": "trn_si_publish", "key": "publish", "name": "Publish", "from_step_id": "stp_si_sched", "to_step_id": "stp_si_done"},
		},
	}, nil)
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, c, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": tmpl.ID, "team_id": "team-s", "name": "scheduled-items"}, &inst)

	stream := openWakeStream(t, env.Daemon.BaseURL(), token, "/v1/agents/me/wakes/stream", "")

	// 1. A schedule that creates (and logs) a work item on every run.
	var sc scheduleView
	expect(t, c, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"name": "daily-post", "interval": "1s", "instance_id": inst.ID, "prompt": "Write the post in {{work_item_id}}.",
		"work_item": map[string]any{"title": "Post for {{date}}", "skip_if_open": true, "fields": map[string]any{"kind": "post"}},
	}, &sc)
	w := nextWake(t, stream, 10*time.Second)
	if w.Data.ScheduleID != sc.ID || !strings.HasPrefix(w.Data.Prompt, "Write the post in wi_") {
		t.Fatalf("wake %+v", w)
	}
	itemID := strings.TrimSuffix(strings.TrimPrefix(w.Data.Prompt, "Write the post in "), ".")
	var item scheduledItemView
	expect(t, c, http.StatusOK, "GET", "/v1/items/"+itemID, nil, &item)
	var fields map[string]any
	_ = json.Unmarshal(item.Fields, &fields)
	if item.CurrentStepID != "stp_si_todo" || !strings.HasPrefix(item.Title, "Post for ") || fields["schedule_id"] != sc.ID || fields["kind"] != "post" {
		t.Fatalf("scheduled item %+v", item)
	}
	// skip_if_open: while it is open, later runs make no items and no wakes.
	select {
	case f := <-stream:
		t.Fatalf("woken again while the item is open: %+v", f)
	case <-time.After(2500 * time.Millisecond):
	}
	var items []scheduledItemView
	expect(t, c, http.StatusOK, "GET", "/v1/instances/"+inst.ID+"/items", nil, &items)
	if len(items) != 1 {
		t.Fatalf("items while open = %d", len(items))
	}
	var audit struct {
		Events []map[string]any `json:"events"`
	}
	expect(t, c, http.StatusOK, "GET", "/v1/audit?workflow_id="+inst.ID+"&event_type=schedule_fired", nil, &audit)
	if len(audit.Events) != 1 || audit.Events[0]["workflow_id"] != inst.ID {
		t.Fatalf("schedule_fired audit = %v", audit.Events)
	}
	expect(t, c, http.StatusNoContent, "DELETE", "/v1/schedules/"+sc.ID, nil, nil)
	expect(t, c, http.StatusNoContent, "POST", "/v1/wakes/"+w.Data.WakeID+"/ack", nil, nil)

	// 2. Approving the gate with fields_patch sets publish_at and arms the
	// next step's timed wake in one action.
	expect(t, c, http.StatusOK, "PATCH", "/v1/items/"+itemID, map[string]any{"assigned_agent_id": "e2e-agent-s"}, nil)
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+itemID+"/transition", map[string]any{"transition_id": "trn_si_review"}, nil)
	expect(t, c, http.StatusBadRequest, "POST", "/v1/items/"+itemID+"/approve", map[string]any{"fields_patch": map[string]any{"publish_at": "tomorrow"}}, nil)
	publishAt := time.Now().UTC().Add(2 * time.Second).Format(time.RFC3339)
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+itemID+"/approve", map[string]any{"fields_patch": map[string]any{"publish_at": publishAt}}, &item)
	if item.CurrentStepID != "stp_si_sched" {
		t.Fatalf("approved item %+v", item)
	}
	var list struct {
		Schedules []struct {
			ID           string `json:"id"`
			Enabled      bool   `json:"enabled"`
			OnlyInStepID string `json:"only_in_step_id"`
			RunAt        string `json:"run_at"`
		} `json:"schedules"`
	}
	expect(t, c, http.StatusOK, "GET", "/v1/schedules?work_item_id="+itemID, nil, &list)
	if len(list.Schedules) != 1 || !list.Schedules[0].Enabled || list.Schedules[0].OnlyInStepID != "stp_si_sched" || list.Schedules[0].RunAt != publishAt {
		t.Fatalf("armed schedules = %+v", list.Schedules)
	}
	timed := nextWake(t, stream, 10*time.Second)
	if timed.Data.ScheduleID != list.Schedules[0].ID || timed.Data.Prompt != "Publish "+item.Title+" now ("+itemID+")" {
		t.Fatalf("timed wake %+v", timed)
	}

	// 3. A schedule bound to the item is cancelled when the item closes.
	var bound scheduleView
	expect(t, c, http.StatusCreated, "POST", "/v1/schedules", map[string]any{
		"run_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "work_item_id": itemID, "only_in_step_id": "stp_si_sched",
	}, &bound)
	expect(t, c, http.StatusOK, "POST", "/v1/items/"+itemID+"/transition", map[string]any{"transition_id": "trn_si_publish"}, nil)
	var got scheduleView
	expect(t, c, http.StatusOK, "GET", "/v1/schedules/"+bound.ID, nil, &got)
	if got.Enabled || got.NextRunAt != nil {
		t.Fatalf("bound schedule after the item closed %+v", got)
	}
}

// Callers with instance:write and work_item:write manage their own schedules
// that create work items, without schedule:write.
func TestSchedules_OwnWorkItems(t *testing.T) {
	as := protectedEnv(t)
	boss, dev := as("boss"), as("dev")
	var tpl, inst, prot, sc struct {
		ID string `json:"id"`
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/templates", map[string]any{"name": "own"}, &tpl)
	expect(t, dev, http.StatusOK, "PATCH", "/v1/templates/"+tpl.ID, map[string]any{
		"steps": []map[string]any{{"id": "stp_own", "key": "todo", "name": "Todo", "type": "task", "position": 0}},
	}, nil)
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "own"}, &inst)
	expect(t, boss, http.StatusCreated, "POST", "/v1/instances", map[string]any{"template_id": tpl.ID, "team_id": "tm", "name": "prot", "protected": true}, &prot)
	expect(t, boss, http.StatusCreated, "POST", "/v1/policy/rules", map[string]any{"project": "*", "principals": []string{"eve"}, "capabilities": []string{"work_item:write"}}, nil)

	body := func(extra map[string]any) map[string]any {
		b := map[string]any{"interval": "1m", "work_item": map[string]any{"instance_id": inst.ID, "title": "Triage {{date}}", "skip_if_open": true}}
		for k, v := range extra {
			b[k] = v
		}
		return b
	}
	expect(t, as("eve"), http.StatusForbidden, "POST", "/v1/schedules", body(nil), nil)
	expect(t, dev, http.StatusCreated, "POST", "/v1/schedules", body(nil), &sc)
	path := "/v1/schedules/" + sc.ID
	for _, extra := range []map[string]any{
		{"agent_id": "ops"},
		{"target": "https://hooks.example/x"},
		{"work_item_id": "wi_00000000"},
		{"interval": "30s"},
		{"instance_id": prot.ID},
		{"work_item": map[string]any{"instance_id": prot.ID, "title": "x"}},
	} {
		expect(t, dev, http.StatusForbidden, "POST", "/v1/schedules", body(extra), nil)
		expect(t, dev, http.StatusForbidden, "PATCH", path, extra, nil)
	}

	// It runs, and the item is there.
	expect(t, dev, http.StatusOK, "PATCH", path, map[string]any{"run_at": time.Now().UTC().Format(time.RFC3339)}, nil)
	eventually(t, "the scheduled item", func() bool {
		var items []scheduledItemView
		expect(t, dev, http.StatusOK, "GET", "/v1/instances/"+inst.ID+"/items", nil, &items)
		return len(items) == 1 && strings.HasPrefix(items[0].Title, "Triage 2")
	})
	expect(t, dev, http.StatusNoContent, "DELETE", path, nil, nil)
}
