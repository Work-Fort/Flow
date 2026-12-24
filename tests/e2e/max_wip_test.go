// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestMaxWIP_QueueStartsItemsOneByOne covers max_wip with rules on wip end to
// end: of items created at the same moment one starts, a gate step keeps the
// next one waiting, and a final step starts it.
func TestMaxWIP_QueueStartsItemsOneByOne(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	call := func(what string, want int, do func(string, any, any) (int, []byte, error), path string, body, out any) string {
		t.Helper()
		status, raw, err := do(path, body, out)
		if err != nil || status != want {
			t.Fatalf("%s: status=%d body=%s err=%v, want %d", what, status, raw, err, want)
		}
		return string(raw)
	}

	var tmpl struct {
		ID string `json:"id"`
	}
	call("create template", http.StatusCreated, c.PostJSON, "/v1/templates", map[string]any{"name": "Queue", "key": "queue"}, &tmpl)
	call("add steps", http.StatusOK, c.PatchJSON, "/v1/templates/"+tmpl.ID, map[string]any{
		"steps": []map[string]any{
			{"id": "stp_q_queued", "key": "queued", "name": "Queued", "type": "task", "position": 0},
			{"id": "stp_q_running", "key": "running", "name": "Running", "type": "task", "position": 1},
			{"id": "stp_q_check", "key": "check", "name": "Check", "type": "gate", "position": 2,
				"approval": map[string]any{"mode": "any", "required_approvers": 1, "approver_role_id": ""}},
			{"id": "stp_q_done", "key": "done", "name": "Done", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": "trn_q_start", "key": "start", "name": "Start", "from_step_id": "stp_q_queued", "to_step_id": "stp_q_running"},
			{"id": "trn_q_check", "key": "check", "name": "Check", "from_step_id": "stp_q_running", "to_step_id": "stp_q_check"},
			{"id": "trn_q_accept", "key": "accept", "name": "Accept", "from_step_id": "stp_q_check", "to_step_id": "stp_q_done"},
		},
	}, nil)

	start := []map[string]any{{"transition": map[string]any{"transition": "start"}}}
	inst := map[string]any{"key": "queue", "name": "Queue", "template_id": tmpl.ID, "team_id": "team-eng", "max_wip": 1,
		"rules": []map[string]any{
			{"key": "say", "on": "item.created", "do": []map[string]any{{"post": map[string]any{"channel": "queue", "text": "NEW {{item.title}} wip={{wip}}"}}}},
			{"key": "first", "on": "item.created", "when": "wip == 0", "do": start},
			{"key": "next", "on": "instance.idle", "when": "size(ready) > 0", "do": start},
		}}
	var got struct {
		MaxWIP int `json:"max_wip"`
	}
	call("create instance", http.StatusCreated, c.PostJSON, "/v1/instances", inst, &got)
	if got.MaxWIP != 1 {
		t.Fatalf("max_wip = %d, want 1", got.MaxWIP)
	}
	call("negative max_wip", http.StatusUnprocessableEntity, c.PatchJSON, "/v1/instances/queue", map[string]any{"max_wip": -1}, nil)

	type item struct {
		ID   string `json:"id"`
		Step string `json:"current_step_id"`
	}
	add := func(title string) (item, error) {
		var w item
		status, raw, err := c.PostJSON("/v1/instances/queue/items", map[string]any{"title": title}, &w)
		if err == nil && status != http.StatusCreated {
			err = fmt.Errorf("status=%d body=%s", status, raw)
		}
		return w, err
	}
	at := func(step string) []string {
		t.Helper()
		var all []item
		if status, raw, err := c.GetJSON("/v1/instances/queue/items", &all); err != nil || status != http.StatusOK {
			t.Fatalf("list items: status=%d body=%s err=%v", status, raw, err)
		}
		var ids []string
		for _, w := range all {
			if w.Step == step {
				ids = append(ids, w.ID)
			}
		}
		return ids
	}
	type run struct {
		RuleKey string `json:"rule_key"`
		Status  string `json:"status"`
	}
	// settled reports whether all rule runs ended and rule has run n times.
	settled := func(rule string, n int) bool {
		t.Helper()
		var runs []run
		if status, raw, err := c.GetJSON("/v1/instances/queue/rule-runs", &runs); err != nil || status != http.StatusOK {
			t.Fatalf("rule runs: status=%d body=%s err=%v", status, raw, err)
		}
		for _, r := range runs {
			if r.Status == "pending" {
				return false
			}
			if r.RuleKey == rule {
				n--
			}
		}
		return n <= 0
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Go(func() { _, errs[i] = add(fmt.Sprintf("twin%d", i)) })
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatalf("create item: %v", err)
		}
	}
	eventually(t, "the rules of both items", func() bool { return settled("say", 2) && len(at("stp_q_running")) > 0 })
	running, queued := at("stp_q_running"), at("stp_q_queued")
	if len(running) != 1 || len(queued) != 1 {
		t.Fatalf("running = %v, queued = %v; want one each", running, queued)
	}
	active, waiting := running[0], queued[0]

	transition := func(id, key string, want int) string {
		t.Helper()
		return call(key+" "+id, want, c.PostJSON, "/v1/items/"+id+"/transition", map[string]any{"transition_id": key, "actor_agent_id": "a_dev"}, nil)
	}
	if raw := transition(waiting, "start", http.StatusConflict); !strings.Contains(raw, "max_wip") {
		t.Errorf("refused start = %s, want it to name max_wip", raw)
	}
	transition(active, "check", http.StatusOK)

	// The item at the gate still counts, for new items and for the waiting one.
	if _, err := add("late"); err != nil {
		t.Fatal(err)
	}
	said := func(text string) bool {
		for _, m := range env.Sharkfin.Messages() {
			if m.Channel == "queue" && strings.Contains(m.Body, text) {
				return true
			}
		}
		return false
	}
	eventually(t, "wip=1 for an item created meanwhile", func() bool { return said("NEW late wip=1") })
	if got := at("stp_q_queued"); len(got) != 2 {
		t.Fatalf("queued while one is at the gate = %v, want 2", got)
	}

	call("approve", http.StatusOK, c.PostJSON, "/v1/items/"+active+"/approve", map[string]any{"agent_id": "a_lead"}, nil)
	eventually(t, "the next item to start", func() bool { return len(at("stp_q_running")) == 1 && settled("next", 1) })
	if done, running, queued := at("stp_q_done"), at("stp_q_running"), at("stp_q_queued"); len(done) != 1 || done[0] != active || running[0] != waiting || len(queued) != 1 {
		t.Errorf("done = %v, running = %v, queued = %v; want %s done and %s running", done, running, queued, active, waiting)
	}
}
