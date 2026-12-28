// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// workerNexus is a fake Nexus that accepts every worker operation. While
// stuck is set, deleting an existing work drive fails.
type workerNexus struct {
	mu           sync.Mutex
	stuck        bool
	haveWork     bool
	vmsCreated   int
	workDeleted  int
	workAttempts int
}

func (n *workerNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if serveSourceDrive(w, r) {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case r.Method == http.MethodGet:
		http.Error(w, "not found", http.StatusNotFound)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/drives/wrk-"):
		if !n.haveWork {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		n.workAttempts++
		if n.stuck {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		n.workDeleted++
		n.haveWork = false
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		if r.URL.Path == "/v1/drives/clone" {
			var b struct{ Name string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			n.haveWork = n.haveWork || strings.HasPrefix(b.Name, "wrk-")
		}
		if r.URL.Path == "/v1/vms" {
			n.vmsCreated++
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}
}

func (n *workerNexus) get(f func() int) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return f()
}

// eventuallyTimeout only tells a hang from a slow daemon: eventually returns as
// soon as its condition holds. One step can be dozens of commits in a row, and
// each takes a good part of a second on a busy Postgres.
const eventuallyTimeout = time.Minute

// eventually waits until ok reports true. Wait for one step at a time, and for
// what Flow has finished rather than for what a fake was asked.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(eventuallyTimeout)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// startWorkerItem creates a work item with worker VMs enabled, moves it into
// and out of the worker step, and waits for the first (failing) teardown.
func startWorkerItem(t *testing.T) (*harness.Env, *harness.Client, *workerNexus, string, *harness.GitRepo) {
	t.Helper()
	nexus := &workerNexus{stuck: true}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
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
	eventually(t, "spawn", func() bool { return nexus.get(func() int { return nexus.vmsCreated }) == 1 })
	before := nexus.get(func() int { return nexus.workAttempts })
	moveItem(t, c, item.ID, "trn_df_review")
	eventually(t, "failed teardown", func() bool { return nexus.get(func() int { return nexus.workAttempts }) > before })
	return env, c, nexus, item.ID, repo
}

func moveItem(t *testing.T, c *harness.Client, itemID, transitionID string) {
	t.Helper()
	if status, body, err := c.PostJSON("/v1/items/"+itemID+"/transition",
		map[string]any{"transition_id": transitionID}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("transition %s: status=%d body=%s err=%v", transitionID, status, body, err)
	}
}

func TestWorkerTeardown_ResumesAfterRestart(t *testing.T) {
	env, _, nexus, _, _ := startWorkerItem(t)
	nexus.get(func() int { nexus.stuck = false; return 0 })
	env.Daemon.Restart(t)
	eventually(t, "teardown after restart", func() bool { return nexus.get(func() int { return nexus.workDeleted }) > 0 })
}

func TestWorkerTeardown_ReworkDoesNotReuseWorker(t *testing.T) {
	env, c, nexus, itemID, repo := startWorkerItem(t)
	rework := func() {
		moveItem(t, c, itemID, "trn_df_gate")
		reviewer := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-rev", "reviewer", "Reviewer", "user"))
		if status, body, err := reviewer.PostJSON("/v1/items/"+itemID+"/reject",
			map[string]any{"comment": "again"}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("reject: status=%d body=%s err=%v", status, body, err)
		}
	}

	// Still stuck: the rework removes nothing and spawns nothing.
	before := nexus.get(func() int { return nexus.workAttempts })
	rework()
	eventually(t, "teardown retried on rework", func() bool { return nexus.get(func() int { return nexus.workAttempts }) > before })
	time.Sleep(200 * time.Millisecond)
	if got := nexus.get(func() int { return nexus.vmsCreated }); got != 1 {
		t.Fatalf("vms created = %d, want 1 while teardown is outstanding", got)
	}

	// Once the old worker can be removed, the next rework gets a fresh one.
	nexus.get(func() int { nexus.stuck = false; return 0 })
	repo.Commit(t, "feat/w", "feat/w", "rework")
	moveItem(t, c, itemID, "trn_df_review")
	rework()
	eventually(t, "respawn", func() bool { return nexus.get(func() int { return nexus.vmsCreated }) == 2 })
}
