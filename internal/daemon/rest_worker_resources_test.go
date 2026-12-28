// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
	"github.com/Work-Fort/Flow/internal/infra/evaluators"
	"github.com/Work-Fort/Flow/internal/infra/runtime/stub"
	"github.com/Work-Fort/Flow/internal/infra/sqlite"
	"github.com/Work-Fort/Flow/internal/workflow"
)

// driveLauncher makes Flow check shares and drives.
type driveLauncher struct{ *stub.Driver }

func (driveLauncher) WorkerDriveName(_ context.Context, ref, _ string) (string, error) {
	return ref, nil
}

func TestWorkerResourceRoutes(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := workflow.SeedBuiltinTemplates(ctx, store); err != nil {
		t.Fatal(err)
	}
	_ = store.CreateVocabulary(ctx, &domain.Vocabulary{ID: "voc", Name: "v"})
	for _, n := range []string{"a", "b"} {
		if err := store.CreateProject(ctx, &domain.Project{ID: "prj_" + n, Name: n, ChannelName: "#" + n, VocabularyID: "voc"}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateInstance(ctx, &domain.WorkflowInstance{ID: "ins_" + n, Key: "key-" + n, TemplateID: workflow.BuiltinDualForgeSDLCTemplateID, TemplateVersion: 1,
			Name: n, ProjectID: "prj_" + n, Status: domain.InstanceStatusActive}); err != nil {
			t.Fatal(err)
		}
	}
	pol := mustPolicy(t, `{"flow": [
		{"project": "*", "principals": ["admin"], "capabilities": ["policy:operate", "instance:read", "instance:write"]},
		{"project": "a", "principals": ["lead"], "capabilities": ["instance:read", "instance:write"]}]}`)
	mux, _, _, _, _, err := buildMux(ServerConfig{Evaluators: evaluators.New(), Store: store, Health: NewHealthService(), Policy: pol,
		Workers: driveLauncher{stub.New()}, WorkerDefaults: workflow.WorkerDefaults{}})
	if err != nil {
		t.Fatal(err)
	}
	do := func(user string, status int, method, path string, body any) string {
		t.Helper()
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-User", user)
		w := httptest.NewRecorder()
		headerIdentity(mux).ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s %s = %d %s, want %d", user, method, path, w.Code, w.Body, status)
		}
		return w.Body.String()
	}
	const path = "/v1/worker-resources"
	owner := func(kind, id string) obj { return obj{"kind": kind, "id": id} }
	put := func(name string, owners ...obj) obj {
		return obj{"kind": "drive", "name": name, "owners": append([]obj{}, owners...)}
	}

	do("lead", 403, "PUT", path, put("a-state", owner("instance", "ins_a")))
	do("", 403, "GET", path, nil)
	do("admin", 422, "PUT", path, put("a-state", owner("instance", "ins_gone")))
	do("admin", 422, "PUT", path, put("a-*", owner("instance", "ins_a")))
	do("admin", 422, "PUT", path, obj{"kind": "drive", "name": "a-state"}) // owners left out by mistake
	if out := do("admin", 200, "PUT", path, put("a-state", owner("instance", "key-a"), owner("project", "b"))); !strings.Contains(out, `"ins_a"`) || !strings.Contains(out, `"prj_b"`) {
		t.Errorf("keys not resolved: %s", out)
	}
	do("admin", 200, "PUT", path, put("b-state", owner("instance", "ins_b")))

	// A lead sees only its project's owners.
	if out := do("lead", 200, "GET", path+"?kind=drive", nil); !strings.Contains(out, "ins_a") || strings.Contains(out, "prj_b") || strings.Contains(out, "b-state") {
		t.Errorf("lead sees %s", out)
	}
	if out := do("admin", 200, "GET", path, nil); !strings.Contains(out, "prj_b") || !strings.Contains(out, "b-state") {
		t.Errorf("admin sees %s", out)
	}

	// Turning the setting off needs policy:operate; keeping it off does not.
	cfg := func(c string) obj {
		return obj{"integration_configs": []obj{{"adapter_type": "runtime", "config": json.RawMessage(c)}}}
	}
	do("lead", 200, "PATCH", "/v1/instances/ins_a", cfg(`{"master_drive":"a-state","shares":[]}`))
	do("lead", 403, "PATCH", "/v1/instances/ins_a", cfg(`{"master_drive":"b-state"}`))
	if out := do("lead", 403, "PATCH", "/v1/instances/ins_a", cfg(`{"keep_resources_in_scope":false}`)); !strings.Contains(out, "policy:operate") {
		t.Errorf("refusal = %s", out)
	}
	create := cfg(`{"keep_resources_in_scope":false}`)
	for k, v := range map[string]string{"template_id": workflow.BuiltinDualForgeSDLCTemplateID, "team_id": "t", "name": "new", "project_id": "prj_a"} {
		create[k] = v
	}
	do("lead", 403, "POST", "/v1/instances", create)
	// A second runtime config, first once stored because of its ID, can't hide it.
	two := []obj{{"id": "ic_z", "adapter_type": "runtime", "config": obj{}},
		{"id": "ic_a", "adapter_type": "Runtime", "config": obj{"keep_resources_in_scope": false}}}
	create["integration_configs"] = two
	for _, user := range []string{"lead", "admin"} {
		for method, path := range map[string]string{"POST": "/v1/instances", "PATCH": "/v1/instances/ins_a"} {
			body := create
			if method == "PATCH" {
				body = obj{"integration_configs": two}
			}
			if out := do(user, 422, method, path, body); !strings.Contains(out, "only one runtime config") {
				t.Errorf("%s: %s", method, out)
			}
		}
	}
	do("admin", 200, "PATCH", "/v1/instances/ins_a", cfg(`{"keep_resources_in_scope":false}`))
	do("lead", 200, "PATCH", "/v1/instances/ins_a", obj{"name": "renamed"})
	do("lead", 200, "PATCH", "/v1/instances/ins_a", cfg(`{"keep_resources_in_scope":false,"master_drive":"b-state"}`))
	do("lead", 403, "PATCH", "/v1/instances/ins_a", cfg(`{"master_drive":"b-state"}`)) // on again: checked
	do("lead", 200, "PATCH", "/v1/instances/ins_a", cfg(`{}`))
	evs, err := store.ListAuditEventsFiltered(ctx, domain.AuditFilter{EventType: string(domain.AuditEventWorkerResourceScopeChanged), WorkflowID: "ins_a"})
	if err != nil || len(evs) != 2 || fmt.Sprint(evs[0].AgentID, evs[1].AgentID) != "adminlead" {
		t.Errorf("audit = %+v, %v", evs, err)
	}
	if out := do("lead", 200, "GET", path+"/check", nil); !strings.Contains(out, `"refused":[]`) || !strings.Contains(out, `"implicit":[]`) || !strings.Contains(out, `"unchecked":[]`) {
		t.Errorf("check = %s", out)
	}
}
