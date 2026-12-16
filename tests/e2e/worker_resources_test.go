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

// driveNexus is a fake Nexus whose drives exist by name and as "id-<name>". It
// records clones and can be at its VM limit.
type driveNexus struct {
	mu     sync.Mutex
	full   bool
	asked  int // VMs asked for
	cloned []string
	shares [][]string
}

func (n *driveNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(v)
	}
	ref, isDrive := strings.CutPrefix(r.URL.Path, "/v1/drives/")
	switch {
	case r.Method == http.MethodGet && isDrive:
		name := strings.TrimPrefix(ref, "id-")
		reply(map[string]string{"id": "id-" + name, "name": name})
	case r.Method == http.MethodGet, r.Method == http.MethodDelete:
		http.Error(w, "not found", http.StatusNotFound)
	case ref == "clone":
		var b struct {
			Source string `json:"source_volume_ref"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.cloned = append(n.cloned, b.Source)
		reply(map[string]string{"id": "c"})
	case r.URL.Path == "/v1/vms":
		n.asked++
		if n.full {
			http.Error(w, "vm count quota exceeded", http.StatusForbidden)
			return
		}
		var b struct{ Shares []string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.shares = append(n.shares, b.Shares)
		reply(map[string]string{"id": "vm"})
	default:
		reply(map[string]string{"id": "x"})
	}
}

func (n *driveNexus) with(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

type resourceEnv struct {
	*harness.Env
	c     *harness.Client
	nexus *driveNexus
	prj   map[string]string // project IDs by name
}

func newResourceEnv(t *testing.T) *resourceEnv {
	t.Helper()
	e := &resourceEnv{nexus: &driveNexus{}, prj: map[string]string{}}
	srv := httptest.NewServer(e.nexus)
	t.Cleanup(srv.Close)
	e.Env = harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL))
	t.Cleanup(func() { e.Cleanup(t) })
	e.c = harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	for _, name := range []string{"alpha", "beta"} {
		e.prj[name] = e.post(t, "/v1/projects", map[string]any{"name": name, "channel_name": "#" + name})
	}
	return e
}

func (e *resourceEnv) post(t *testing.T, path string, body any) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if status, resp, err := e.c.PostJSON(path, body, &out); err != nil || status != http.StatusCreated {
		t.Fatalf("POST %s: status=%d body=%s err=%v", path, status, resp, err)
	}
	return out.ID
}

func runtimeConfigs(cfg map[string]any) []map[string]any {
	return []map[string]any{{"adapter_type": "runtime", "config": cfg}}
}

func instanceBody(project string, cfg map[string]any) map[string]any {
	return map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "w",
		"project_id": project, "integration_configs": runtimeConfigs(cfg)}
}

// limit restarts Flow so that alpha and beta each have their own drives and
// only alpha has the media share.
func (e *resourceEnv) limit(t *testing.T) {
	t.Helper()
	var l []string
	for name, id := range e.prj {
		l = append(l, "drive:"+name+"-state="+id, "drive:"+name+"-secrets="+id)
	}
	e.Daemon.Restart(t, "--worker-resource-projects", strings.Join(append(l, "share:media="+e.prj["alpha"]), ","))
}

// start creates an item and moves it into the worker step.
func (e *resourceEnv) start(t *testing.T, inst, repo string) string {
	t.Helper()
	id := e.post(t, "/v1/instances/"+inst+"/items", map[string]any{"title": "w", "fields": map[string]any{"combine_repo": repo}})
	moveItem(t, e.c, id, "trn_df_start")
	return id
}

type workerState struct {
	State string `json:"state"`
	Error string `json:"last_spawn_error"`
}

func (e *resourceEnv) waitFor(t *testing.T, item, state string) workerState {
	t.Helper()
	var got workerState
	eventually(t, "worker state "+state, func() bool {
		got = workerState{}
		_, _, err := e.c.GetJSON("/v1/items/"+item+"/worker", &got)
		return err == nil && got.State == state
	})
	return got
}

func TestWorkerResources_Starts(t *testing.T) {
	e := newResourceEnv(t)
	beta := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{}))
	thief := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{"secrets_drive": "id-alpha-secrets"}))
	media := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], map[string]any{"shares": []string{"media"}}))
	alpha := e.post(t, "/v1/instances", instanceBody(e.prj["alpha"], map[string]any{"shares": []string{" media "}, "master_drive": "id-alpha-state"}))

	// Without limits nothing is refused, and a full node queues the start.
	e.nexus.with(func() { e.nexus.full = true })
	queued := e.start(t, beta, "alpha")
	e.waitFor(t, queued, "waiting_for_slot")
	e.nexus.with(func() {
		if !slices.Equal(e.nexus.cloned, []string{"alpha-state", "alpha-secrets"}) {
			t.Errorf("without limits: cloned %v", e.nexus.cloned)
		}
		e.nexus.full, e.nexus.cloned = false, nil
	})

	e.limit(t)
	refused := func(what, item, resource string) {
		t.Helper()
		got := e.waitFor(t, item, "spawn_failed")
		if !strings.Contains(got.Error, `"`+resource+`" is not allowed`) || strings.Contains(got.Error, "prj_") {
			t.Errorf("%s: error = %q", what, got.Error)
		}
	}
	refused("queued before the restart", queued, "alpha-state")
	refused("item field", e.start(t, beta, "alpha"), "alpha-state")
	refused("drive ID in the config", e.start(t, thief, "beta"), "id-alpha-secrets")
	refused("share in the config", e.start(t, media, "beta"), "media")
	before := spawnFailures(t, e.c, beta)
	if status, body, err := e.c.PostJSON("/v1/items/"+queued+"/worker/restart", nil, nil); err != nil || status/100 != 2 {
		t.Fatalf("restart: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "failure after a restart", func() bool { return spawnFailures(t, e.c, beta) == before+1 })
	e.nexus.with(func() {
		if len(e.nexus.cloned) != 0 || len(e.nexus.shares) != 0 {
			t.Errorf("refused starts cloned %v, created VMs with %v", e.nexus.cloned, e.nexus.shares)
		}
	})

	e.start(t, alpha, "alpha")
	eventually(t, "allowed start", func() (ok bool) {
		e.nexus.with(func() { ok = len(e.nexus.shares) == 1 })
		return ok
	})
	e.nexus.with(func() {
		if !slices.Equal(e.nexus.cloned, []string{"id-alpha-state", "id-alpha-secrets"}) || !slices.Equal(e.nexus.shares[0], []string{"media"}) {
			t.Errorf("cloned %v, shares %v", e.nexus.cloned, e.nexus.shares)
		}
	})
}

func spawnFailures(t *testing.T, c *harness.Client, inst string) int {
	t.Helper()
	var got struct {
		Events []struct{} `json:"events"`
	}
	if status, body, err := c.GetJSON("/v1/audit?event_type=worker_spawn_failed&workflow_id="+inst, &got); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
	}
	return len(got.Events)
}

func TestWorkerResources_ConfigSave(t *testing.T) {
	e := newResourceEnv(t)
	old := map[string]any{"repo": "alpha", "shares": []string{"media"}}
	existing := e.post(t, "/v1/instances", instanceBody(e.prj["beta"], old))
	e.limit(t)

	save := func(what string, want int, do func() (int, []byte, error)) {
		t.Helper()
		status, body, err := do()
		if err != nil || status != want || strings.Contains(string(body), "alpha-state=") ||
			(want == http.StatusForbidden && (!strings.Contains(string(body), "is not allowed") || strings.Contains(string(body), "prj_"))) {
			t.Errorf("%s: status=%d body=%s err=%v, want %d", what, status, body, err, want)
		}
	}
	create := func(project string, cfg map[string]any) func() (int, []byte, error) {
		return func() (int, []byte, error) {
			return e.c.PostJSON("/v1/instances", instanceBody(e.prj[project], cfg), nil)
		}
	}
	patch := func(body map[string]any) func() (int, []byte, error) {
		return func() (int, []byte, error) { return e.c.PatchJSON("/v1/instances/"+existing, body, nil) }
	}
	save("own resources", http.StatusCreated, create("alpha", old))
	save("own drive by ID", http.StatusCreated, create("beta", map[string]any{"master_drive": "id-beta-state"}))
	save("other project's drives", http.StatusForbidden, create("beta", map[string]any{"repo": "alpha"}))
	save("other project's drive by ID", http.StatusForbidden, create("beta", map[string]any{"secrets_drive": "id-alpha-secrets"}))
	save("other project's share", http.StatusForbidden, create("beta", map[string]any{"shares": []string{"media"}}))
	save("rename", http.StatusOK, patch(map[string]any{"name": "new"}))
	save("unchanged resources", http.StatusOK, patch(map[string]any{"integration_configs": append(runtimeConfigs(old),
		map[string]any{"adapter_type": "combine", "config": map[string]any{"repo": "beta"}})}))
	save("new share", http.StatusForbidden, patch(map[string]any{"integration_configs": runtimeConfigs(map[string]any{"repo": "alpha", "shares": []string{"other"}})}))
	save("own drives again", http.StatusOK, patch(map[string]any{"integration_configs": runtimeConfigs(map[string]any{"repo": "beta"})}))
}
