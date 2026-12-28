// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	flowauth "github.com/Work-Fort/Flow/internal/auth"
	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/policy"
	"github.com/Work-Fort/Flow/internal/workflow"
)

const workersPolicy = `{"flow": [
	{"project": "alpha", "principals": ["alice"], "capabilities": ["work_item:read"]},
	{"project": "alpha", "principals": ["bob"], "capabilities": ["work_item:read", "instance:write"]}
]}`

type workersEnv struct {
	mux *http.ServeMux
	drv *stub.Driver
	svc *workflow.Service
}

func newWorkersEnv(t *testing.T) *workersEnv {
	t.Helper()
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc_test", Name: "test"}); err != nil {
		t.Fatal(err)
	}
	drv := stub.New()
	for _, name := range []string{"alpha", "beta"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: "prj_" + name, Name: name, ChannelName: "#" + name, VocabularyID: "voc_test"}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{
			ID: "ins_" + name, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
			TeamID: "tm_1", ProjectID: "prj_" + name, Name: name + "-sdlc", Status: domain.InstanceStatusActive,
			IntegrationConfigs: []domain.IntegrationConfig{{ID: "ic_" + name, InstanceID: "ins_" + name, AdapterType: workflow.RuntimeAdapterType,
				Config: json.RawMessage(`{"master_drive":"m","secrets_drive":"s"}`)}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateWorkItem(ctx, &domain.WorkItem{
			ID: "wi_" + name, InstanceID: "ins_" + name, Title: name + " item",
			CurrentStepID: "stp_df_in_progress", Priority: domain.PriorityNormal,
		}); err != nil {
			t.Fatal(err)
		}
		drv.SetWorker(domain.WorkerStatus{WorkItemID: "wi_" + name, VMName: "worker-wi-" + name, State: domain.WorkerStateRunning}, "")
	}

	path := filepath.Join(t.TempDir(), "permissions.hujson")
	if err := os.WriteFile(path, []byte(workersPolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	pol, err := policy.NewReloader(ctx, path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pol.Close)

	svc := workflow.New(store, nil, evaluators.New()).WithWorkers(drv, workflow.WorkerDefaults{Image: "img"})
	mux := http.NewServeMux()
	registerWorkerRoutes(humago.New(mux, huma.DefaultConfig("test", "1")), svc, NewAuthzService(store, pol))
	return &workersEnv{mux: mux, drv: drv, svc: svc}
}

func (e *workersEnv) do(t *testing.T, user, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	req = req.WithContext(flowauth.ContextWithIdentity(req.Context(),
		flowauth.Identity{Subject: user, Username: user, AuthMethod: "oidc"}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec
}

func TestWorkerRoutes_ListIsProjectScoped(t *testing.T) {
	e := newWorkersEnv(t)
	for user, want := range map[string][]string{"alice": {"wi_alpha"}, "mallory": {}} {
		rec := e.do(t, user, http.MethodGet, "/v1/workers")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", user, rec.Code, rec.Body)
		}
		var got []workflow.WorkerInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, w := range got {
			ids = append(ids, w.WorkItemID)
			if w.State != domain.WorkerStateRunning {
				t.Errorf("%s: %s state = %q", user, w.WorkItemID, w.State)
			}
		}
		if !slices.Equal(ids, want) && !(len(ids) == 0 && len(want) == 0) {
			t.Errorf("%s: workers = %v, want %v", user, ids, want)
		}
	}
	if rec := e.do(t, "alice", http.MethodGet, "/v1/workers?instance_id=ins_beta"); rec.Code != http.StatusForbidden {
		t.Fatalf("explicit unauthorized instance: status %d", rec.Code)
	}
	if rec := e.do(t, "alice", http.MethodGet, "/v1/workers?instance_id=ins_alpha"); rec.Code != http.StatusOK {
		t.Fatalf("explicit authorized instance: status %d", rec.Code)
	}
}

func TestWorkerRoutes_InspectAndLogs(t *testing.T) {
	e := newWorkersEnv(t)
	if rec := e.do(t, "alice", http.MethodGet, "/v1/items/wi_beta/worker"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-project inspect: status %d", rec.Code)
	}
	rec := e.do(t, "alice", http.MethodGet, "/v1/items/wi_alpha/worker")
	var info workflow.WorkerInfo
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &info) != nil || info.State != domain.WorkerStateRunning || !info.InWorkerSteps {
		t.Fatalf("inspect: %d %s", rec.Code, rec.Body)
	}

	if rec := e.do(t, "alice", http.MethodGet, "/v1/items/wi_alpha/worker/logs"); rec.Code != http.StatusNotFound {
		t.Fatalf("logs unavailable: status %d %s", rec.Code, rec.Body)
	}
	e.drv.SetWorker(domain.WorkerStatus{WorkItemID: "wi_alpha", State: domain.WorkerStateRunning}, "booting\nworking\n")
	rec = e.do(t, "alice", http.MethodGet, "/v1/items/wi_alpha/worker/logs?tail=10")
	if rec.Code != http.StatusOK || rec.Body.String() != "booting\nworking\n" || rec.Header().Get(WorkerLogSourceHeader) != workflow.WorkerLogSourceLive {
		t.Fatalf("logs: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	rec = e.do(t, "alice", http.MethodGet, "/v1/items/wi_alpha/worker/logs?follow=true")
	if rec.Code != http.StatusOK || rec.Body.String() != "booting\nworking\n" {
		t.Fatalf("follow logs: %d %q", rec.Code, rec.Body)
	}
	if rec := e.do(t, "alice", http.MethodGet, "/v1/items/wi_beta/worker/logs"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-project logs: status %d", rec.Code)
	}
}

func TestWorkerRoutes_ControlNeedsInstanceWrite(t *testing.T) {
	e := newWorkersEnv(t)
	for _, action := range []string{"restart", "stop"} {
		if rec := e.do(t, "alice", http.MethodPost, "/v1/items/wi_alpha/worker/"+action); rec.Code != http.StatusForbidden {
			t.Fatalf("%s with read only: status %d", action, rec.Code)
		}
		if rec := e.do(t, "bob", http.MethodPost, "/v1/items/wi_beta/worker/"+action); rec.Code != http.StatusForbidden {
			t.Fatalf("%s cross-project: status %d", action, rec.Code)
		}
	}

	rec := e.do(t, "bob", http.MethodPost, "/v1/items/wi_alpha/worker/restart")
	var res workflow.WorkerActionResult
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.Action != "restart" || !res.Queued {
		t.Fatalf("restart: %d %s", rec.Code, rec.Body)
	}
	e.svc.WaitWorkers()
	if calls := e.drv.Calls(); !slices.Equal(calls, []string{"TeardownWorker:wi_alpha", "SpawnWorker:wi_alpha"}) {
		t.Fatalf("restart calls = %v", calls)
	}

	if rec := e.do(t, "bob", http.MethodPost, "/v1/items/wi_alpha/worker/stop"); rec.Code != http.StatusOK {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body)
	}
	e.svc.WaitWorkers()
	rec = e.do(t, "bob", http.MethodGet, "/v1/items/wi_alpha/worker")
	var info workflow.WorkerInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.State != "stopped" || !info.OperatorStopped || info.StoppedBy != "bob" || info.StoppedAt == nil {
		t.Fatalf("after stop: %+v", info)
	}
	if rec := e.do(t, "bob", http.MethodPost, "/v1/items/wi_nope/worker/stop"); rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
		t.Fatalf("missing item: status %d", rec.Code)
	}
}
