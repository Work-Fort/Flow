// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// Stages of a worker start at which statefulNexus can hold Flow up.
const (
	holdCreate = "create" // before the VM is created
	holdStart  = "start"  // after it is created, before it is started
	holdReply  = "reply"  // after it is started, before Flow hears of it
)

var workerRunRe = regexp.MustCompile(`FLOW_WORKER_RUN_ID\W+(run_[0-9a-f]+)`)

// statefulNexus is a fake Nexus that keeps its VMs and drives. While hold is
// set, the matching request blocks until release is closed and then fails.
type statefulNexus struct {
	mu      sync.Mutex
	vms     map[string]string // name -> state
	drives  map[string]bool
	created int
	runIDs  []string // FLOW_WORKER_RUN_ID of each VM create, also of a held one
	hold    string
	held    chan struct{} // closed once a request is held
	release chan struct{}
}

func newStatefulNexus(hold string) *statefulNexus {
	return &statefulNexus{vms: map[string]string{}, drives: map[string]bool{}, hold: hold,
		held: make(chan struct{}), release: make(chan struct{})}
}

// serveSourceDrive answers the lookup of a repository's drive, which every fake
// Nexus has. A worker's own drives (wrk-, sec-) are left to the fake.
func serveSourceDrive(w http.ResponseWriter, r *http.Request) bool {
	ref, ok := strings.CutPrefix(r.URL.Path, "/v1/drives/")
	if !ok || r.Method != http.MethodGet || strings.HasPrefix(ref, "wrk-") || strings.HasPrefix(ref, "sec-") {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"id": "id-" + ref, "name": ref})
	return true
}

// vmName maps a VM ID ("id-<name>") or name to its name.
func vmName(ref string) string { return strings.TrimPrefix(ref, "id-") }

func (n *statefulNexus) wait(stage string) {
	if n.hold != stage {
		return
	}
	n.hold = ""
	close(n.held)
	n.mu.Unlock()
	<-n.release
	n.mu.Lock()
}

func (n *statefulNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if serveSourceDrive(w, r) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	path := r.URL.Path
	reply := func(status int, body string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/vms/"):
		name := vmName(strings.TrimPrefix(path, "/v1/vms/"))
		if st, ok := n.vms[name]; ok {
			reply(http.StatusOK, `{"id":"id-`+name+`","name":"`+name+`","state":"`+st+`"}`)
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	case r.Method == http.MethodGet:
		http.Error(w, "not found", http.StatusNotFound)
	case r.Method == http.MethodPost && path == "/v1/drives/clone":
		var b struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.drives[b.Name] = true
		reply(http.StatusCreated, `{"id":"id-`+b.Name+`","node_id":"node-1"}`)
	case r.Method == http.MethodPost && path == "/v1/vms":
		var b struct{ Name string }
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &b)
		id := ""
		if m := workerRunRe.FindSubmatch(body); m != nil {
			id = string(m[1])
		}
		n.runIDs = append(n.runIDs, id)
		if n.hold == holdCreate {
			n.wait(holdCreate)
			http.Error(w, "gone", http.StatusServiceUnavailable)
			return
		}
		n.vms[b.Name] = "created"
		n.created++
		reply(http.StatusCreated, `{"id":"id-`+b.Name+`"}`)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/start"):
		name := vmName(strings.TrimSuffix(strings.TrimPrefix(path, "/v1/vms/"), "/start"))
		if n.hold == holdStart {
			n.wait(holdStart)
			http.Error(w, "gone", http.StatusServiceUnavailable)
			return
		}
		n.vms[name] = "running"
		n.wait(holdReply)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/stop"):
		name := vmName(strings.TrimSuffix(strings.TrimPrefix(path, "/v1/vms/"), "/stop"))
		if _, ok := n.vms[name]; !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		n.vms[name] = "stopped"
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v1/vms/"):
		name := vmName(strings.TrimPrefix(path, "/v1/vms/"))
		if _, ok := n.vms[name]; !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		delete(n.vms, name)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete && strings.HasPrefix(path, "/v1/drives/"):
		name := strings.TrimPrefix(path, "/v1/drives/")
		if !n.drives[name] {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		delete(n.drives, name)
		w.WriteHeader(http.StatusNoContent)
	default: // attach, heartbeat, ...
		reply(http.StatusOK, `{}`)
	}
}

// snapshot returns the VM states, the drive count and how many VMs were created.
func (n *statefulNexus) snapshot() (map[string]string, int, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	vms := map[string]string{}
	for k, v := range n.vms {
		vms[k] = v
	}
	return vms, len(n.drives), n.created
}

type workerStartEnv struct {
	env   *harness.Env
	c     *harness.Client
	nexus *statefulNexus
	inst  string
	item  string
}

// startHeldWorker moves a new item into its worker step and waits until Flow
// is held at the given stage of the start.
func startHeldWorker(t *testing.T, hold string) *workerStartEnv {
	t.Helper()
	nexus := newStatefulNexus(hold)
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		select {
		case <-nexus.release:
		default:
			close(nexus.release)
		}
	})
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--nexus-teardown-reconcile-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s"}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	select {
	case <-nexus.held:
	case <-time.After(10 * time.Second):
		t.Fatalf("the start never reached stage %q", hold)
	}
	return &workerStartEnv{env: env, c: c, nexus: nexus, inst: inst.ID, item: item.ID}
}

func (e *workerStartEnv) workerState(t *testing.T) string {
	t.Helper()
	return e.worker(t).State
}

type workerInfo struct {
	State           string `json:"state"`
	PendingTeardown bool   `json:"pending_teardown"`
	Runs            []struct {
		ID     string `json:"id"`
		TeamID string `json:"team_id"`
	} `json:"runs"`
}

func (e *workerStartEnv) worker(t *testing.T) workerInfo {
	t.Helper()
	var w workerInfo
	if status, body, err := e.c.GetJSON("/v1/items/"+e.item+"/worker", &w); err != nil || status != http.StatusOK {
		t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
	}
	return w
}

func (e *workerStartEnv) spawnedEvents(t *testing.T) int {
	t.Helper()
	var audit struct {
		Events []struct{} `json:"events"`
	}
	if status, body, err := e.c.GetJSON("/v1/audit?workflow_id="+e.inst+"&event_type=worker_spawned", &audit); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
	}
	return len(audit.Events)
}

// restart kills Flow while it is held, then lets the held request end.
func (e *workerStartEnv) restart(t *testing.T) {
	t.Helper()
	if st := e.workerState(t); st != "start_pending" {
		t.Fatalf("state before the restart = %q, want start_pending", st)
	}
	e.env.Daemon.Restart(t)
	close(e.nexus.release)
}

func TestWorkerStart_SurvivesFlowRestart(t *testing.T) {
	for _, tc := range []struct {
		hold    string
		created int // VMs created in all: a running worker is adopted, not replaced
	}{
		{hold: holdCreate, created: 1},
		{hold: holdStart, created: 2},
		{hold: holdReply, created: 1},
	} {
		t.Run(tc.hold, func(t *testing.T) {
			e := startHeldWorker(t, tc.hold)
			e.restart(t)
			eventually(t, "a running worker", func() bool { return e.workerState(t) == "running" })
			time.Sleep(300 * time.Millisecond) // several reconciler passes

			if n := e.spawnedEvents(t); n != 1 {
				t.Fatalf("worker_spawned events = %d, want 1", n)
			}
			vms, drives, created := e.nexus.snapshot()
			running := 0
			for _, st := range vms {
				if st == "running" {
					running++
				}
			}
			if len(vms) != 1 || running != 1 || drives != 2 || created != tc.created {
				t.Fatalf("nexus: vms=%v drives=%d created=%d; want one running VM, 2 drives, %d created", vms, drives, created, tc.created)
			}

			// Every try, before and after the restart, is the same run.
			runs := e.worker(t).Runs
			if len(runs) != 1 || runs[0].ID == "" || runs[0].TeamID != "team-eng" {
				t.Fatalf("runs = %+v, want one of team-eng", runs)
			}
			e.nexus.mu.Lock()
			defer e.nexus.mu.Unlock()
			for _, id := range e.nexus.runIDs {
				if id != runs[0].ID {
					t.Errorf("VMs were created with run IDs %q, want %s", e.nexus.runIDs, runs[0].ID)
				}
			}
		})
	}
}

func TestWorkerStart_LeftStepDuringRestart(t *testing.T) {
	for name, leave := range map[string]func(t *testing.T, e *workerStartEnv){
		"item moves on": func(t *testing.T, e *workerStartEnv) { moveItem(t, e.c, e.item, "trn_df_review") },
		"operator stop": func(t *testing.T, e *workerStartEnv) {
			if status, body, err := e.c.PostJSON("/v1/items/"+e.item+"/worker/stop", nil, nil); err != nil || status >= 300 {
				t.Fatalf("stop: status=%d body=%s err=%v", status, body, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := startHeldWorker(t, holdStart) // a VM and clones exist
			e.restart(t)
			leave(t, e)
			// A start that was already launching replaces the old VM and
			// clones, so for a moment there are none before the teardown has
			// run. The teardown is pending from before leave returns.
			eventually(t, "the VM and clones removed", func() bool {
				if e.worker(t).PendingTeardown {
					return false
				}
				vms, drives, _ := e.nexus.snapshot()
				return len(vms) == 0 && drives == 0
			})
			_, _, before := e.nexus.snapshot()
			time.Sleep(300 * time.Millisecond) // several reconciler passes
			// Whether the start was run again before the item left does not
			// matter; nothing may be left, or started afterwards.
			if vms, drives, created := e.nexus.snapshot(); len(vms) != 0 || drives != 0 || created != before {
				t.Fatalf("nexus: vms=%v drives=%d created=%d; want nothing left and %d created", vms, drives, created, before)
			}
			if st := e.workerState(t); st == "start_pending" || st == "running" {
				t.Fatalf("state = %q", st)
			}
		})
	}
}
