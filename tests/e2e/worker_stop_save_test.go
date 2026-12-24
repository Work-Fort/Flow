// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// savingNexus is a vmNexus that records the grace period of every stop of a
// running VM, and whose worker saves its work when it is stopped.
type savingNexus struct {
	*vmNexus
	mu     sync.Mutex
	graces []int
	onStop func()
}

func (n *savingNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if name, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/vms/"), "/stop"); ok && r.Method == http.MethodPost {
		var running bool
		n.with(func() { running = n.vms[name] == "running" })
		var b struct {
			GraceSec int `json:"grace_sec"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		if running {
			n.mu.Lock()
			n.graces = append(n.graces, b.GraceSec)
			onStop := n.onStop
			n.onStop = nil
			n.mu.Unlock()
			if onStop != nil {
				onStop()
			}
		}
	}
	n.vmNexus.ServeHTTP(w, r)
}

func (n *savingNexus) stops() []int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.graces)
}

// An operator's stop gives the worker 90 seconds and reports what it pushed to
// wip/<item>; the teardown after a hand-in gives it 10 and looks for nothing.
func TestWorkerStop_SavesUnpushedWork(t *testing.T) {
	nexus := &savingNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--worker-spawn-grace", "0s"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "saves",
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

	type view struct {
		State           string `json:"state"`
		PendingTeardown bool   `json:"pending_teardown"`
		WorkSave        *struct {
			StopID string `json:"stop_id"`
			Branch string `json:"branch"`
			Pushed bool   `json:"pushed"`
			Commit string `json:"commit"`
			Error  string `json:"error"`
		} `json:"work_save"`
		WipBranch *struct {
			Name   string `json:"name"`
			Commit string `json:"commit"`
		} `json:"wip_branch"`
	}
	inspect := func() (w view) {
		t.Helper()
		if status, body, err := c.GetJSON("/v1/items/"+item.ID+"/worker", &w); err != nil || status != http.StatusOK {
			t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
		}
		return w
	}
	act := func(action string) string {
		t.Helper()
		var res struct {
			StopID       string `json:"stop_id"`
			WipBranch    string `json:"wip_branch"`
			StopGraceSec int    `json:"stop_grace_sec"`
		}
		if status, body, err := c.PostJSON("/v1/items/"+item.ID+"/worker/"+action, nil, &res); err != nil || status != http.StatusOK ||
			res.StopID == "" || res.WipBranch != "wip/"+item.ID || res.StopGraceSec != 90 {
			t.Fatalf("%s: status=%d body=%s err=%v", action, status, body, err)
		}
		return res.StopID
	}

	moveItem(t, c, item.ID, "trn_df_start")
	eventually(t, "worker running", func() bool { return inspect().State == "running" })
	if w := inspect(); w.WipBranch != nil || w.WorkSave != nil {
		t.Fatalf("before the stop: %+v", w)
	}

	// The worker pushes its work while it is stopping.
	var saved string
	nexus.mu.Lock()
	nexus.onStop = func() { saved = repo.Commit(t, "wip/"+item.ID, "feat/w", "wip") }
	nexus.mu.Unlock()
	stop := act("stop")
	eventually(t, "worker stopped", func() bool { w := inspect(); return w.State == "stopped" && !w.PendingTeardown })
	w := inspect()
	if w.WorkSave == nil || w.WorkSave.StopID != stop || !w.WorkSave.Pushed || w.WorkSave.Commit != saved || w.WorkSave.Branch != "wip/"+item.ID || w.WorkSave.Error != "" {
		t.Fatalf("work save = %+v, want commit %s", w.WorkSave, saved)
	}
	if w.WipBranch == nil || w.WipBranch.Name != "wip/"+item.ID || w.WipBranch.Commit != saved {
		t.Fatalf("wip branch = %+v", w.WipBranch)
	}

	// There is no worker for the first restart to stop. The second one's worker
	// pushes nothing, so the branch that is still there does not count.
	act("restart")
	eventually(t, "worker restarted", func() bool { return inspect().State == "running" })
	stop = act("restart")
	eventually(t, "second outcome", func() bool { w := inspect(); return w.WorkSave.StopID == stop && w.State == "running" })
	if w := inspect(); w.WorkSave.Pushed || w.WorkSave.Commit != saved {
		t.Fatalf("work save without a push = %+v", w.WorkSave)
	}

	moveItem(t, c, item.ID, "trn_df_review")
	eventually(t, "teardown after the hand-in", func() bool { return !inspect().PendingTeardown && len(nexus.stops()) == 3 })
	if got := nexus.stops(); !slices.Equal(got, []int{90, 90, 10}) {
		t.Fatalf("stop graces = %v, want 90, 90, 10", got)
	}
	if w := inspect(); w.WorkSave.StopID != stop || w.WipBranch == nil {
		t.Fatalf("after the hand-in: %+v", w)
	}
}
