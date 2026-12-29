// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// workerAttemptLease is a workfort.flow.v1.WorkerAttemptLease as Hive reads it.
type workerAttemptLease struct {
	AttemptID       string    `json:"attempt_id"`
	AgentID         string    `json:"agent_id"`
	LeaseGeneration string    `json:"lease_generation"`
	NodeID          string    `json:"node_id"`
	DriveID         string    `json:"drive_id"`
	Active          bool      `json:"active"`
	LeaseExpiresAt  time.Time `json:"lease_expires_at"`
}

// Only the worker of an agent that Hive gives as active gets a lease. The others
// run without one, so Hive finds none to issue certificates for.
func TestWorkerLease_AgentAccessState(t *testing.T) {
	for name, c := range map[string]struct {
		state string
		want  int
	}{
		"active":   {harness.AgentActive, http.StatusOK},
		"disabled": {harness.AgentDisabled, http.StatusNotFound},
		"absent":   {"", http.StatusNotFound}, // an older Hive
	} {
		t.Run(name, func(t *testing.T) {
			nexus := newStatefulNexus("")
			attempts := make(chan string, 8)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(bytes.NewReader(body))
					if m := spawnAttemptRe.FindSubmatch(body); m != nil {
						select {
						case attempts <- string(m[1]):
						default:
						}
					}
				}
				nexus.ServeHTTP(w, r)
			}))
			t.Cleanup(srv.Close)
			repo := harness.NewGitRepo(t, "app")
			repo.Branch(t, "feat/w", true)
			combine := httptest.NewServer(repo.Handler(t))
			t.Cleanup(combine.Close)
			env := harness.NewEnv(t,
				harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL, "FLOW_BOOTSTRAP_ADMIN=kazw"),
				harness.WithEnvExtraArgs("--combine-url", combine.URL))
			t.Cleanup(func() { env.Cleanup(t) })
			env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "app-dev", Username: "app-dev", AgentAccessState: c.state})
			as := func(name string) *harness.Client {
				return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
			}
			dev, hive := as("dev"), as("service-hive")
			expect(t, as("kazw"), http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
				map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"*"}},
				map[string]any{"project": "*", "principals": []string{"service-hive"}, "capabilities": []string{"worker_lease:read"}},
			}}, nil)
			var inst, item struct {
				ID string `json:"id"`
			}
			expect(t, dev, http.StatusCreated, "POST", "/v1/instances", map[string]any{
				"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
				"integration_configs": []map[string]any{
					{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": "app-dev"}},
				},
			}, &inst)
			expect(t, dev, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{
				"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
			}, &item)
			moveItem(t, dev, item.ID, "trn_df_start")
			eventually(t, "a running worker", func() bool {
				vms, _, _ := nexus.snapshot()
				return vms["worker-"+strings.ReplaceAll(item.ID, "_", "-")] == "running"
			})
			expect(t, hive, c.want, "GET", "/v1/worker-attempts/"+<-attempts+"/lease", nil, nil)
		})
	}
}

// Hive can verify the lease of a running worker, also after Flow restarted, and
// sees it end as soon as the item leaves the worker's step. The right to do so
// gives nothing else, and no other right gives it.
func TestWorkerLease(t *testing.T) {
	nexus := newStatefulNexus("")
	var mu sync.Mutex
	var attempts []string
	var holdCleanup atomic.Bool
	stopping := make(chan struct{})
	var release sync.Once
	letStop := func() { release.Do(func() { close(stopping) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
			body, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(body))
			if m := spawnAttemptRe.FindSubmatch(body); m != nil {
				mu.Lock()
				attempts = append(attempts, string(m[1]))
				mu.Unlock()
			}
		}
		if r.Method == http.MethodDelete && holdCleanup.Load() {
			<-stopping // the cleanup takes as long as the test wants
		}
		nexus.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(letStop)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL, "FLOW_BOOTSTRAP_ADMIN=kazw"),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--nexus-teardown-reconcile-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	t.Cleanup(letStop) // before the daemon stops
	env.Hive.SetPrincipals(harness.HivePrincipal{Kind: "agent", Principal: "app-dev", Username: "app-dev", AgentAccessState: harness.AgentActive})
	as := func(name string) *harness.Client {
		return harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-"+name, name, name, nil))
	}
	admin, dev, hive := as("kazw"), as("dev"), as("service-hive")
	path := func(attempt string) string { return "/v1/worker-attempts/" + attempt + "/lease" }

	expect(t, hive, http.StatusForbidden, "GET", path("spa_none"), nil, nil) // no policy yet
	expect(t, admin, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "*", "principals": []string{"dev"}, "capabilities": []string{"*"}},
		map[string]any{"project": "*", "principals": []string{"service-hive"}, "capabilities": []string{"worker_lease:read"}},
	}}, nil)
	expect(t, hive, http.StatusNotFound, "GET", path("spa_none"), nil, nil)

	var inst, item struct {
		ID string `json:"id"`
	}
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": "app-dev"}},
		},
	}, &inst)
	expect(t, dev, http.StatusCreated, "POST", "/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &item)
	nexusID := strings.ReplaceAll(item.ID, "_", "-")
	moveItem(t, dev, item.ID, "trn_df_start")
	running := func() bool {
		vms, _, _ := nexus.snapshot()
		return vms["worker-"+nexusID] == "running"
	}
	eventually(t, "a running worker", running)
	mu.Lock()
	if len(attempts) != 1 {
		t.Fatalf("attempts = %q, want one", attempts)
	}
	attempt := attempts[0]
	mu.Unlock()

	check := func(active bool) {
		t.Helper()
		var l workerAttemptLease
		expect(t, hive, http.StatusOK, "GET", path(attempt), nil, &l)
		if l.AttemptID != attempt || l.AgentID != "app-dev" || l.LeaseGeneration != "1" || l.NodeID != "node-1" || l.DriveID != "id-sec-"+nexusID {
			t.Errorf("lease = %+v", l)
		}
		if l.Active != active || active != l.LeaseExpiresAt.After(time.Now()) {
			t.Errorf("active = %v until %s, want %v", l.Active, l.LeaseExpiresAt, active)
		}
	}
	check(true)
	for _, c := range []*harness.Client{dev, admin} { // "*" and bootstrap admins don't have it
		expect(t, c, http.StatusForbidden, "GET", path(attempt), nil, nil)
	}
	expect(t, harness.NewClientNoAuth(env.Daemon.BaseURL()), http.StatusUnauthorized, "GET", path(attempt), nil, nil)
	expect(t, hive, http.StatusForbidden, "GET", "/v1/items/"+item.ID, nil, nil)
	expect(t, hive, http.StatusForbidden, "GET", "/v1/items/"+item.ID+"/worker", nil, nil)

	env.Daemon.Restart(t)
	check(true)

	holdCleanup.Store(true)
	moveItem(t, dev, item.ID, "trn_df_review")
	if _, drives, _ := nexus.snapshot(); drives == 0 {
		t.Fatal("the cleanup is over already")
	}
	check(false) // the VM and its drives are still there
	letStop()
	eventually(t, "the worker removed", func() bool {
		vms, drives, _ := nexus.snapshot()
		return len(vms) == 0 && drives == 0
	})
	check(false)
}
