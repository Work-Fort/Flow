// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// nodesEnv is a Flow with two Nexus nodes.
type nodesEnv struct {
	c    *harness.Client
	a, b *vmNexus
	urls []string
}

func newNodesEnv(t *testing.T) *nodesEnv {
	t.Helper()
	e := &nodesEnv{a: &vmNexus{vms: map[string]string{}, logs: "on a\n"}, b: &vmNexus{vms: map[string]string{}, logs: "on b\n"}}
	for _, n := range []*vmNexus{e.a, e.b} {
		srv := httptest.NewServer(n)
		t.Cleanup(srv.Close)
		e.urls = append(e.urls, srv.URL)
	}
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+strings.Join(e.urls, ",")),
		harness.WithEnvExtraArgs("--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s"))
	t.Cleanup(func() { env.Cleanup(t) })
	e.c = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	return e
}

func (e *nodesEnv) configs(nodes map[string]any) []map[string]any {
	cfg := map[string]any{"keep_resources_in_scope": false, "master_drive": "repo-state", "secrets_drive": "repo-secrets"}
	for k, v := range nodes {
		cfg[k] = v
	}
	return []map[string]any{{"adapter_type": "runtime", "config": cfg}}
}

func (e *nodesEnv) instance(t *testing.T, name string, nodes map[string]any) string {
	t.Helper()
	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := e.c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": name, "integration_configs": e.configs(nodes),
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	return inst.ID
}

func (e *nodesEnv) start(t *testing.T, inst string) string {
	t.Helper()
	var item struct {
		ID string `json:"id"`
	}
	if status, body, err := e.c.PostJSON("/v1/instances/"+inst+"/items", map[string]any{"title": "w"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, e.c, item.ID, "trn_df_start")
	return item.ID
}

type nodeWorkerView struct {
	State string `json:"state"`
	Live  *struct {
		Node string `json:"node"`
	} `json:"live"`
}

func (e *nodesEnv) worker(t *testing.T, item string) (w nodeWorkerView) {
	t.Helper()
	if status, body, err := e.c.GetJSON("/v1/items/"+item+"/worker", &w); err != nil || status != http.StatusOK {
		t.Fatalf("inspect: status=%d body=%s err=%v", status, body, err)
	}
	return w
}

func (e *nodesEnv) runsOn(t *testing.T, item, node, log string) {
	t.Helper()
	eventually(t, "worker of "+item+" on "+node, func() bool {
		w := e.worker(t, item)
		return w.State == "running" && w.Live != nil && w.Live.Node == node
	})
	if status, body, err := e.c.Do(http.MethodGet, "/v1/items/"+item+"/worker/logs", nil, nil); err != nil || status != http.StatusOK || string(body) != log {
		t.Errorf("logs of %s: status=%d body=%q err=%v, want %q", item, status, body, err, log)
	}
}

func (e *nodesEnv) act(t *testing.T, item, action string) {
	t.Helper()
	if status, body, err := e.c.PostJSON("/v1/items/"+item+"/worker/"+action, nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s err=%v", action, status, body, err)
	}
}

func (n *vmNexus) counts() (vms, created int) {
	n.with(func() { vms, created = len(n.vms), n.created })
	return vms, created
}

// Pointing a board at another node while its worker runs loses nothing: the worker
// goes on where it is, and only the next one starts on the new node.
func TestWorkerNodes_ChangeNodeWhileRunning(t *testing.T) {
	e := newNodesEnv(t)
	inst := e.instance(t, "pinned", map[string]any{"node_url": e.urls[0]})
	item := e.start(t, inst)
	e.runsOn(t, item, e.urls[0], "on a\n")

	if status, body, err := e.c.PatchJSON("/v1/instances/"+inst, map[string]any{"integration_configs": e.configs(map[string]any{"node_url": e.urls[1]})}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("change the node: status=%d body=%s err=%v", status, body, err)
	}
	e.runsOn(t, item, e.urls[0], "on a\n")
	e.act(t, item, "restart")
	e.runsOn(t, item, e.urls[1], "on b\n")
	if vms, created := e.a.counts(); vms != 0 || created != 1 {
		t.Errorf("node a has %d VMs of %d created, want its worker removed", vms, created)
	}

	if status, body, err := e.c.PatchJSON("/v1/instances/"+inst, map[string]any{"integration_configs": e.configs(nil)}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("unpin: status=%d body=%s err=%v", status, body, err)
	}
	e.runsOn(t, item, e.urls[1], "on b\n")
	e.act(t, item, "stop")
	eventually(t, "worker removed from node b", func() bool { vms, _ := e.b.counts(); return vms == 0 })
	if _, created := e.b.counts(); created != 1 {
		t.Errorf("node b created %d VMs, want 1", created)
	}

	for name, nodes := range map[string]map[string]any{
		"both":    {"node_url": e.urls[0], "node_urls": e.urls},
		"unknown": {"node_urls": []string{"http://127.0.0.1:1"}},
	} {
		if status, body, err := e.c.PatchJSON("/v1/instances/"+inst, map[string]any{"integration_configs": e.configs(nodes)}, nil); err != nil || status != http.StatusUnprocessableEntity {
			t.Errorf("%s: status=%d body=%s err=%v, want it refused", name, status, body, err)
		}
	}
}

func TestWorkerNodes_FullNodeSpillsOver(t *testing.T) {
	e := newNodesEnv(t)
	e.a.limit = 1
	for name, nodes := range map[string]map[string]any{"unpinned": nil, "listed": {"node_urls": e.urls}} {
		inst := e.instance(t, name, nodes)
		first := e.start(t, inst)
		e.runsOn(t, first, e.urls[0], "on a\n")
		second := e.start(t, inst)
		e.runsOn(t, second, e.urls[1], "on b\n")
		e.act(t, second, "stop")
		eventually(t, "second worker removed", func() bool { vms, _ := e.b.counts(); return vms == 0 })
		e.runsOn(t, first, e.urls[0], "on a\n")

		e.act(t, first, "stop")
		eventually(t, "first worker removed", func() bool { vms, _ := e.a.counts(); return vms == 0 })
	}
}
