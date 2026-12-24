// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// vmNexus is a fake Nexus that tracks one worker VM's state and serves its
// logs. Without events it has no VM event stream and no heartbeat endpoint
// (like a pre-Phase-1 node).
type vmNexus struct {
	mu       sync.Mutex
	vms      map[string]string // name -> state
	exitCode int
	logs     string
	stopLog  []string // printed on stop: at once, and after the stop was answered
	deleted  []string
	created  int
	limit    int // max_vms; 0 means unlimited

	events chan string // SSE payloads of reaped events; set before serving
	beats  int
}

func (n *vmNexus) serveEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	w.(http.Flusher).Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-n.events:
			_, _ = fmt.Fprintf(w, "event: reaped\ndata: %s\n\n", data)
			w.(http.Flusher).Flush()
		}
	}
}

func (n *vmNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if n.events != nil && r.URL.Path == "/v1/vms/events" {
		n.serveEvents(w, r)
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	writeJSON := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 3 && parts[1] == "vms" && parts[2] != "events":
		state, ok := n.vms[parts[2]]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		body := map[string]any{"id": parts[2], "name": parts[2], "state": state}
		if state == "stopped" {
			body["last_exit_code"], body["exit_reason"] = n.exitCode, "crashed"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	case r.Method == http.MethodGet && len(parts) == 4 && parts[3] == "logs":
		if _, ok := n.vms[parts[2]]; !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, n.logs)
	case r.Method == http.MethodGet:
		http.Error(w, "not found", http.StatusNotFound) // incl. /v1/vms/events
	case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
		var b struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		if n.limit > 0 && len(n.vms) >= n.limit {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = fmt.Fprintf(w, `{"title":"Forbidden","status":403,"detail":"vm count quota exceeded (%d > %d)"}`, len(n.vms)+1, n.limit)
			return
		}
		n.vms[b.Name] = "created"
		n.created++
		writeJSON(map[string]string{"id": b.Name})
	case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "vms" && parts[3] == "heartbeat":
		if n.vms[parts[2]] != "running" || n.events == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		n.beats++
		writeJSON(map[string]string{"id": parts[2]})
	case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "vms" && parts[3] == "start":
		n.vms[parts[2]] = "running"
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "vms" && parts[3] == "stop":
		if n.vms[parts[2]] == "running" && len(n.stopLog) == 2 {
			n.logs += n.stopLog[0]
			time.AfterFunc(300*time.Millisecond, func() { n.with(func() { n.logs += n.stopLog[1] }) })
		}
		n.vms[parts[2]] = "stopped"
		w.WriteHeader(http.StatusOK)
	case r.Method == http.MethodDelete:
		n.deleted = append(n.deleted, r.URL.Path)
		if len(parts) == 3 && parts[1] == "vms" {
			if _, ok := n.vms[parts[2]]; !ok {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			delete(n.vms, parts[2])
		}
		w.WriteHeader(http.StatusNoContent)
	default: // clones, attaches
		writeJSON(map[string]string{"id": "x"})
	}
}

func (n *vmNexus) with(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

type workerView struct {
	WorkItemID        string `json:"work_item_id"`
	State             string `json:"state"`
	LastExitCode      *int   `json:"last_exit_code"`
	ExitReason        string `json:"exit_reason"`
	CrashLogAvailable bool   `json:"crash_log_available"`
	CrashLogSavedAt   string `json:"crash_log_saved_at"`
	OperatorStopped   bool   `json:"operator_stopped"`
	StoppedBy         string `json:"stopped_by"`
	StoppedAt         string `json:"stopped_at"`
	SavedLog          *struct {
		Available   bool   `json:"available"`
		WorkerEnded string `json:"worker_ended"`
	} `json:"saved_log"`
}

func TestWorkerVisibility_SilentDeathRestartStop(t *testing.T) {
	nexus := &vmNexus{vms: map[string]string{}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "visibility",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "repo-state", "secrets_drive": "repo-secrets"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "visible"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")

	inspect := func() workerView {
		t.Helper()
		var w workerView
		if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w
	}
	eventually(t, "worker running", func() bool { return inspect().State == "running" })

	var list []workerView
	if status, body, err := c.GetJSON("/v1/workers?instance_id="+inst.ID, &list); err != nil || status != http.StatusOK || len(list) != 1 || list[0].WorkItemID != item.ID {
		t.Fatalf("list: status=%d body=%s err=%v", status, body, err)
	}

	// The worker dies silently: Flow snapshots its log and cleans up.
	nexus.with(func() {
		for name := range nexus.vms {
			nexus.vms[name] = "stopped"
		}
		nexus.exitCode, nexus.logs = 3, "starting\npanic: lost\n"
	})
	eventually(t, "exit detected and cleaned up", func() bool {
		w := inspect()
		return w.State == "exited" && w.CrashLogAvailable && w.LastExitCode != nil && *w.LastExitCode == 3
	})
	nexus.with(func() {
		if len(nexus.vms) != 0 {
			t.Errorf("exited vm not removed: %v", nexus.vms)
		}
		var clones int
		for _, p := range nexus.deleted {
			if strings.Contains(p, "repo-state") || strings.Contains(p, "repo-secrets") {
				t.Errorf("master drive deleted: %s", p)
			}
			if strings.HasPrefix(p, "/v1/drives/wrk-") || strings.HasPrefix(p, "/v1/drives/sec-") {
				clones++
			}
		}
		if clones < 2 {
			t.Errorf("clones not removed: %v", nexus.deleted)
		}
	})
	status, body, err := c.Do(http.MethodGet, "/v1/items/"+item.ID+"/worker/logs", nil, nil)
	if err != nil || status != http.StatusOK || string(body) != "starting\npanic: lost\n" {
		t.Fatalf("crash log: status=%d body=%q err=%v", status, body, err)
	}

	// Restart brings a fresh worker; stop removes it without a death record.
	if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/worker/restart", nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "worker restarted", func() bool { return inspect().State == "running" })
	if w := inspect(); w.StoppedBy != "" || w.StoppedAt != "" {
		t.Fatalf("running worker stopped by %q at %q", w.StoppedBy, w.StoppedAt)
	}
	nexus.with(func() { nexus.logs, nexus.stopLog = "working\n", []string{"stopping\n", "summary\n"} })
	if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/worker/stop", nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("stop: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "worker stopped", func() bool { w := inspect(); return w.State == "stopped" && w.OperatorStopped })
	if w := inspect(); w.StoppedBy != "dev" || w.StoppedAt == "" {
		t.Fatalf("stopped by %q at %q", w.StoppedBy, w.StoppedAt)
	}
	// The stopped worker's log replaced the crash log, with what it printed while
	// it was stopping, although Flow restarts before it removes the worker.
	env.Daemon.Restart(t)
	c = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	eventually(t, "stopped worker removed", func() (gone bool) {
		nexus.with(func() { gone = len(nexus.vms) == 0 })
		return gone
	})
	if w := inspect(); w.SavedLog == nil || !w.SavedLog.Available || w.SavedLog.WorkerEnded != "normal" {
		t.Fatalf("saved log = %+v", w.SavedLog)
	}
	status, body, err = c.Do(http.MethodGet, "/v1/items/"+item.ID+"/worker/logs", nil, nil)
	if err != nil || status != http.StatusOK || string(body) != "working\nstopping\nsummary\n" {
		t.Fatalf("log of the stopped worker: status=%d body=%q err=%v", status, body, err)
	}
	// Both workers stay on record, also across the restart of Flow.
	var runs []struct {
		Outcome string `json:"outcome"`
		EndedBy string `json:"ended_by"`
		EndedAt string `json:"ended_at"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/worker/runs", &runs); err != nil || status != http.StatusOK || len(runs) != 2 ||
		runs[0].Outcome != "crashed" || runs[1].Outcome != "stopped" || runs[1].EndedBy != "dev" || runs[0].EndedAt == "" || runs[1].EndedAt == "" {
		t.Fatalf("runs: status=%d body=%s err=%v", status, body, err)
	}
	if n := func() (n int) { nexus.with(func() { n = nexus.created }); return }(); n != 2 {
		t.Fatalf("vms created = %d, want 2", n)
	}
}

// A running worker gets a heartbeat. When Nexus removes it all the same, Flow
// records the reason, although the event follows the removal, and still has the
// log it saved with the heartbeat.
func TestWorkerReaped_HeartbeatReasonAndSavedLog(t *testing.T) {
	nexus := &vmNexus{vms: map[string]string{}, logs: "compiling\n", events: make(chan string)}
	srv := httptest.NewServer(nexus)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s"))
	t.Cleanup(srv.Close) // after the daemon, which holds the event stream open
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "reaped",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "repo-state", "secrets_drive": "repo-secrets"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "quiet"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	beats := func() (n int) { nexus.with(func() { n = nexus.beats }); return }
	eventually(t, "heartbeat", func() bool { return beats() > 0 })
	time.Sleep(500 * time.Millisecond) // several sweeps, and time to save the log
	if n := beats(); n != 1 {
		t.Fatalf("heartbeats = %d, want 1 within the interval", n)
	}

	var vm string
	nexus.with(func() {
		for vm = range nexus.vms {
			delete(nexus.vms, vm)
		}
	})
	time.Sleep(500 * time.Millisecond) // the sweep notices first
	select {
	case nexus.events <- fmt.Sprintf(`{"type":"reaped","vm_id":%q,"vm_name":%q,"reason":"idle_timeout"}`, vm, vm):
	case <-time.After(10 * time.Second):
		t.Fatal("flow is not following the event stream")
	}
	var w workerView
	eventually(t, "reap recorded", func() bool {
		if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w.State == "reaped"
	})
	if w.ExitReason != "idle_timeout" || !w.CrashLogAvailable || w.CrashLogSavedAt == "" {
		t.Fatalf("worker = %+v", w)
	}
	status, body, err := c.Do(http.MethodGet, "/v1/items/"+item.ID+"/worker/logs", nil, nil)
	if err != nil || status != http.StatusOK || string(body) != "compiling\n" {
		t.Fatalf("saved log: status=%d body=%q err=%v", status, body, err)
	}
}

// A start refused at the VM limit waits, also across a Flow restart, and goes
// ahead once another worker is torn down.
func TestWorkerQueue_WaitsForSlotAcrossRestart(t *testing.T) {
	nexus := &vmNexus{vms: map[string]string{}, limit: 1}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/x", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	client := func() *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	}
	c := client()

	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "queue",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	state := func(id string) string {
		t.Helper()
		var w workerView
		if status, body, err := c.GetJSON("/v1/items/"+id+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w.State
	}
	var ids []string
	for _, want := range []string{"running", "waiting_for_slot"} {
		var item struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
			"title": want, "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/x", "base_branch": "master"},
		}, &item); err != nil || status != http.StatusCreated {
			t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
		}
		moveItem(t, c, item.ID, "trn_df_start")
		eventually(t, want, func() bool { return state(item.ID) == want })
		ids = append(ids, item.ID)
	}

	env.Daemon.Restart(t)
	c = client()
	if got := state(ids[1]); got != "waiting_for_slot" {
		t.Fatalf("after restart: state = %s", got)
	}
	moveItem(t, c, ids[0], "trn_df_review")
	eventually(t, "queued worker running", func() bool { return state(ids[1]) == "running" })
}

// A freed slot goes to the instance with the higher slot_priority, although a
// worker of another instance has waited longer; at its slot_share that instance
// lets the other one go first.
func TestWorkerQueue_SlotPriorityAndShare(t *testing.T) {
	nexus := &vmNexus{vms: map[string]string{}, limit: 1}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/x", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	create := func(path string, body map[string]any, want int) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if status, resp, err := c.PostJSON(path, body, &out); err != nil || status != want {
			t.Fatalf("POST %s: status=%d body=%s err=%v, want %d", path, status, resp, err, want)
		}
		return out.ID
	}
	instance := func(name string, slots map[string]any, want int) string {
		t.Helper()
		cfg := map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s"}
		for k, v := range slots {
			cfg[k] = v
		}
		return create("/v1/instances", map[string]any{
			"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name,
			"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": cfg}},
		}, want)
	}
	type view struct {
		State string `json:"state"`
		Queue struct {
			Position int    `json:"position"`
			Waiting  int    `json:"waiting"`
			Reason   string `json:"reason"`
		} `json:"spawn_queue"`
	}
	inspect := func(id string) view {
		t.Helper()
		var w view
		if status, body, err := c.GetJSON("/v1/items/"+id+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w
	}
	start := func(inst, state string) string {
		t.Helper()
		id := create("/v1/instances/"+inst+"/items", map[string]any{
			"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/x", "base_branch": "master"},
		}, http.StatusCreated)
		moveItem(t, c, id, "trn_df_start")
		eventually(t, state, func() bool { return inspect(id).State == state })
		return id
	}

	instance("bad", map[string]any{"slot_share": -1}, http.StatusUnprocessableEntity)
	low := instance("low", nil, http.StatusCreated)
	high := instance("high", map[string]any{"slot_priority": 10, "slot_share": 1}, http.StatusCreated)

	running := start(low, "running")
	older := start(low, "waiting_for_slot")
	first := start(high, "waiting_for_slot")
	second := start(high, "waiting_for_slot")
	if w := inspect(older); w.Queue.Position != 3 || w.Queue.Waiting != 3 || !strings.Contains(w.Queue.Reason, "higher slot priority") {
		t.Fatalf("older start: %+v", w)
	}

	moveItem(t, c, running, "trn_df_review")
	eventually(t, "the higher slot_priority first", func() bool { return inspect(first).State == "running" })
	if got := inspect(older).State; got != "waiting_for_slot" {
		t.Fatalf("older start of the lower instance: %s", got)
	}
	// The first start leaves the queue just after its VM runs.
	eventually(t, "the start over the share to say so", func() bool {
		w := inspect(second)
		return w.Queue.Position == 1 && w.Queue.Reason == "team is using its 1 of 1 shared slots"
	})

	nexus.with(func() { nexus.limit = 2 })
	// Any new start makes Flow look for free slots.
	last := start(low, "waiting_for_slot")
	eventually(t, "the other team at the share", func() bool { return inspect(older).State == "running" })
	if got := inspect(second).State; got != "waiting_for_slot" {
		t.Fatalf("start over the share: %s", got)
	}
	moveItem(t, c, last, "trn_df_review") // nobody else waits now
	moveItem(t, c, older, "trn_df_review")
	eventually(t, "a free slot used beyond the share", func() bool { return inspect(second).State == "running" })
}
