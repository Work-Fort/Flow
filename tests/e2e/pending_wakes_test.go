// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// wakeQueueEnv is a Flow with one worker instance, a Nexus with room for limit
// VMs, and the sleeping agent "sleepy", which needs a slot there to start.
type wakeQueueEnv struct {
	*harness.Env
	nexus *vmNexus
	inst  string
}

func newWakeQueueEnv(t *testing.T, limit int, args ...string) *wakeQueueEnv {
	t.Helper()
	e := &wakeQueueEnv{nexus: &vmNexus{vms: map[string]string{}, limit: limit}}
	srv := httptest.NewServer(e.nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/x", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	e.Env = harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs(append([]string{"--combine-url", combine.URL}, args...)...))
	t.Cleanup(func() { e.Cleanup(t) })
	e.Hive.AddSleepingAgent("sleepy")

	var inst struct {
		ID string `json:"id"`
	}
	expect(t, e.client(), http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "wakes",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s"}},
		},
	}, &inst)
	e.inst = inst.ID
	return e
}

func (e *wakeQueueEnv) client() *harness.Client {
	return harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
}

func (e *wakeQueueEnv) startItem(t *testing.T, title string) string {
	t.Helper()
	var item struct {
		ID string `json:"id"`
	}
	expect(t, e.client(), http.StatusCreated, "POST", "/v1/instances/"+e.inst+"/items", map[string]any{
		"title": title, "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/x", "base_branch": "master"},
	}, &item)
	moveItem(t, e.client(), item.ID, "trn_df_start")
	return item.ID
}

// worker returns the state of an item's worker and why it waits.
func (e *wakeQueueEnv) worker(t *testing.T, id string) (state, reason string) {
	t.Helper()
	var w struct {
		State      string `json:"state"`
		SpawnQueue struct {
			Reason string `json:"reason"`
		} `json:"spawn_queue"`
	}
	expect(t, e.client(), http.StatusOK, "GET", "/v1/items/"+id+"/worker", nil, &w)
	return w.State, w.SpawnQueue.Reason
}

func (e *wakeQueueEnv) running(t *testing.T, id string) func() bool {
	return func() bool { s, _ := e.worker(t, id); return s == "running" }
}

func (e *wakeQueueEnv) noticed(text string) func() bool {
	return func() bool {
		return slices.ContainsFunc(e.Sharkfin.Messages(), func(m harness.SharkfinMessage) bool {
			return m.Channel == "general" && strings.Contains(m.Body, text)
		})
	}
}

func (e *wakeQueueEnv) pendingWakes(t *testing.T) float64 {
	t.Helper()
	resp, err := http.Get(e.Daemon.BaseURL() + "/ui/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m struct {
		Metadata struct {
			Pending *float64 `json:"pending_agent_wakes"`
		} `json:"metadata"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil || m.Metadata.Pending == nil {
		t.Fatalf("/ui/health: %+v, %v", m, err)
	}
	return *m.Metadata.Pending
}

// A mention that finds no room is kept over a restart of Flow, and the agent
// gets the next free slot, before the worker that waits for it.
func TestPendingWakes_GoBeforeQueuedWorkers(t *testing.T) {
	e := newWakeQueueEnv(t, 1)
	e.Hive.SetWakeRoom("sleepy", func() (room bool) {
		e.nexus.with(func() {
			if room = len(e.nexus.vms) < e.nexus.limit; room {
				e.nexus.vms["agent-sleepy"] = "running"
			}
		})
		return room
	})
	first := e.startItem(t, "first")
	eventually(t, "the first worker", e.running(t, first))

	e.Sharkfin.Mention("sleepy", "general", 5)
	eventually(t, "the waiting notice", e.noticed("Waking `sleepy` for #general#5: waiting for room"))
	eventually(t, "the reaction", func() bool { return slices.Contains(e.Sharkfin.Reactions(), "general#5 ⏳") })
	second := e.startItem(t, "second")
	waitsForWake := func() bool {
		s, r := e.worker(t, second)
		return s == "waiting_for_slot" && r == "waiting for agent wake of sleepy"
	}
	eventually(t, "the second worker to wait for the agent", waitsForWake)

	e.Daemon.Restart(t)
	if !waitsForWake() || e.pendingWakes(t) != 1 {
		t.Fatal("the wake did not survive the restart")
	}

	moveItem(t, e.client(), first, "trn_df_review")
	eventually(t, "the agent to be woken", e.noticed("`sleepy` is waking up (#general#5)"))
	if n := e.pendingWakes(t); n != 0 {
		t.Errorf("pending wakes = %v after the wake", n)
	}
	if s, _ := e.worker(t, second); s != "waiting_for_slot" {
		t.Errorf("second worker = %s, want it to wait: the agent has the slot", s)
	}

	// The agent goes back to sleep; the worker gets the slot.
	e.nexus.with(func() { delete(e.nexus.vms, "agent-sleepy") })
	e.Daemon.Restart(t) // tries every queued start at once
	eventually(t, "the second worker", e.running(t, second))
}

// A wake holds back workers only for a while, and is given up in the end.
func TestPendingWakes_HoldAndWakeExpire(t *testing.T) {
	e := newWakeQueueEnv(t, 5, "--wake-max-hold=2s", "--wake-max-age=6s")
	e.Hive.SetWakeRoom("sleepy", func() bool { return false })
	e.Sharkfin.Mention("sleepy", "general", 5)
	eventually(t, "the waiting notice", e.noticed("waiting for room"))
	item := e.startItem(t, "patient")
	eventually(t, "the hold to end", e.noticed("new workers start again"))
	eventually(t, "the worker", e.running(t, item))
	eventually(t, "Flow to give up", e.noticed("could not wake `sleepy` for #general#5 within 6s (no room)"))
	if n := e.pendingWakes(t); n != 0 {
		t.Errorf("pending wakes = %v after giving up", n)
	}
}

// The limit of the hold counts from the first agent that found no room: a later
// one neither makes it longer nor starts another.
func TestPendingWakes_HoldLimitIsShared(t *testing.T) {
	e := newWakeQueueEnv(t, 5, "--wake-max-hold=8s")
	for i, id := range []string{"sleepy", "drowsy", "dozy"} {
		if i > 0 {
			e.Hive.AddSleepingAgent(id)
		}
		e.Hive.SetWakeRoom(id, func() bool { return false })
	}
	ended := func(id string) func() bool { return e.noticed("`" + id + "` (#general#") }

	e.Sharkfin.Mention("sleepy", "general", 5)
	eventually(t, "sleepy to wait", e.noticed("Waking `sleepy`"))
	since := time.Now()
	time.Sleep(5 * time.Second)
	e.Sharkfin.Mention("drowsy", "general", 6)
	eventually(t, "drowsy to wait", e.noticed("Waking `drowsy`"))
	item := e.startItem(t, "patient")
	eventually(t, "the worker to wait for both", func() bool {
		_, r := e.worker(t, item)
		return r == "waiting for agent wake of sleepy, drowsy"
	})
	eventually(t, "the hold to end for sleepy", ended("sleepy"))
	eventually(t, "the hold to end for drowsy", ended("drowsy"))
	if d := time.Since(since); d >= 13*time.Second {
		t.Errorf("workers waited %s: the second agent started its own 8s", d)
	}
	eventually(t, "the worker", e.running(t, item))

	e.Sharkfin.Mention("dozy", "general", 7)
	eventually(t, "dozy to wait", e.noticed("Waking `dozy`"))
	next := e.startItem(t, "next")
	eventually(t, "the next worker", e.running(t, next))
	if ended("dozy")() {
		t.Error("the third agent held back workers")
	}
	if n := e.pendingWakes(t); n != 3 {
		t.Errorf("pending wakes = %v, want 3: all are still tried", n)
	}
}

// A queued wake that is acknowledged needs no start any more, so it stops
// holding back workers long before its next try.
func TestPendingWakes_AcknowledgedWakeIsDropped(t *testing.T) {
	e := newWakeQueueEnv(t, 5)
	e.Hive.SetWakeRoom("sleepy", func() bool { return false })
	agent := harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("sleepy", "sleepy", "Sleepy", "agent"))
	var wake struct {
		WakeID string `json:"wake_id"`
	}
	expect(t, agent, http.StatusCreated, "POST", "/v1/wakes", map[string]any{"prompt": "hi"}, &wake)
	eventually(t, "the refused wake", func() bool { return e.pendingWakes(t) == 1 })
	item := e.startItem(t, "patient")
	eventually(t, "the worker to wait for the agent", func() bool {
		s, r := e.worker(t, item)
		return s == "waiting_for_slot" && r == "waiting for agent wake of sleepy"
	})
	expect(t, agent, http.StatusNoContent, "POST", "/v1/wakes/"+wake.WakeID+"/ack", nil, nil)
	eventually(t, "the worker", e.running(t, item))
	if n := e.pendingWakes(t); n != 0 {
		t.Errorf("pending wakes = %v after the acknowledgement", n)
	}
}
