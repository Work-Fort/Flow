// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// deviceNexus is a fake Nexus that records the VM create bodies and answers
// a VM create that asks for remote_devices with status, or leases the VM a
// device, which only the device list shows.
type deviceNexus struct {
	mu     sync.Mutex
	status int // 0: lease the device
	bodies []map[string]any
}

func (n *deviceNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
		reply(map[string]string{"id": "id-" + ref, "name": ref})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/remote-devices":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"devices": []map[string]any{{"id": "rdev_1", "kind": "adb", "serial": "R5CT", "label": "Pixel 5",
			"lease": map[string]any{"lease_id": "lse_e2e", "device_id": "rdev_1", "vm_id": "vm"}}}})
	case r.Method == http.MethodGet, r.Method == http.MethodDelete:
		http.Error(w, "not found", http.StatusNotFound)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.bodies = append(n.bodies, b)
		if _, asked := b["remote_devices"]; asked && n.status != 0 {
			http.Error(w, "remote device refused", n.status)
			return
		}
		reply(map[string]any{"id": "vm"})
	default:
		reply(map[string]string{"id": "x"})
	}
}

func (n *deviceNexus) with(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

type deviceEnv struct {
	*harness.Env
	c     *harness.Client
	nexus *deviceNexus
}

func newDeviceEnv(t *testing.T) *deviceEnv {
	t.Helper()
	e := &deviceEnv{nexus: &deviceNexus{}}
	srv := httptest.NewServer(e.nexus)
	t.Cleanup(srv.Close)
	e.Env = harness.NewEnv(t, harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL))
	t.Cleanup(func() { e.Cleanup(t) })
	e.Hive.SetPrincipals(
		harness.HivePrincipal{Kind: "user", Principal: "sub-kaz", Username: "kaz"},
		harness.HivePrincipal{Kind: "agent", Principal: "agt_flow_dev", Username: "flow-dev"},
	)
	e.c = harness.NewClient(e.Daemon.BaseURL(), e.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	return e
}

func (e *deviceEnv) post(t *testing.T, path string, body any) string {
	t.Helper()
	var out struct {
		ID string `json:"id"`
	}
	if status, resp, err := e.c.PostJSON(path, body, &out); err != nil || status != http.StatusCreated {
		t.Fatalf("POST %s: status=%d body=%s err=%v", path, status, resp, err)
	}
	return out.ID
}

func (e *deviceEnv) instance(t *testing.T, cfg map[string]any) string {
	t.Helper()
	cfg["keep_resources_in_scope"] = false
	return e.post(t, "/v1/instances", map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng",
		"name": "devices", "integration_configs": runtimeConfigs(cfg)})
}

func (e *deviceEnv) start(t *testing.T, inst string, fields map[string]any) string {
	t.Helper()
	fields["combine_repo"] = "flow"
	id := e.post(t, "/v1/instances/"+inst+"/items", map[string]any{"title": "phone work", "fields": fields})
	moveItem(t, e.c, id, "trn_df_start")
	return id
}

func (e *deviceEnv) state(t *testing.T, item, want string) workerState {
	t.Helper()
	var got workerState
	eventually(t, "worker state "+want, func() bool {
		got = workerState{}
		_, _, err := e.c.GetJSON("/v1/items/"+item+"/worker", &got)
		return err == nil && got.State == want
	})
	return got
}

func (e *deviceEnv) audits(t *testing.T, inst, typ string) []struct{} {
	t.Helper()
	var got struct {
		Events []struct{} `json:"events"`
	}
	if status, body, err := e.c.GetJSON("/v1/audit?event_type="+typ+"&workflow_id="+inst, &got); err != nil || status != http.StatusOK {
		t.Fatalf("audit: status=%d body=%s err=%v", status, body, err)
	}
	return got.Events
}

func (e *deviceEnv) noticesFor(item string) []string {
	var out []string
	for _, m := range e.Sharkfin.Messages() {
		if strings.Contains(m.Body, item) {
			out = append(out, m.Body)
		}
	}
	return out
}

var phoneOfRequester = map[string]any{"worker_identity": []string{"flow-dev"},
	"remote_devices": []map[string]any{{"kind": "adb", "owner": "requester"}}}

func TestRemoteDevices_WithoutDevicesNothingIsSent(t *testing.T) {
	e := newDeviceEnv(t)
	inst := e.instance(t, map[string]any{})
	e.start(t, inst, map[string]any{"requester": "kaz"})
	eventually(t, "vm create", func() (ok bool) { e.nexus.with(func() { ok = len(e.nexus.bodies) == 1 }); return })
	e.nexus.with(func() {
		for _, k := range []string{"remote_devices", "principal"} {
			if _, sent := e.nexus.bodies[0][k]; sent {
				t.Errorf("%s sent without remote devices: %v", k, e.nexus.bodies[0][k])
			}
		}
	})
}

func TestRemoteDevices_SelectorAndPrincipalSentAndAttachRecorded(t *testing.T) {
	e := newDeviceEnv(t)
	inst := e.instance(t, phoneOfRequester)
	item := e.start(t, inst, map[string]any{"requester": "kaz"})
	eventually(t, "attach audit", func() bool { return len(e.audits(t, inst, "remote_device_attached")) == 1 })
	e.nexus.with(func() {
		b := e.nexus.bodies[0]
		devices, _ := json.Marshal(b["remote_devices"])
		if string(devices) != `[{"kind":"adb","owner":"sub-kaz"}]` || b["principal"] != "agt_flow_dev" {
			t.Errorf("remote_devices = %s, principal = %v", devices, b["principal"])
		}
	})
	// Flow writes the timeline entry after the audit event.
	eventually(t, "attach timeline entry", func() bool { return len(e.timeline(t, item)) >= 1 })
	if c := e.timeline(t, item); len(c) != 1 || !strings.Contains(c[0], "attached") || !strings.Contains(c[0], "lse_e2e") {
		t.Errorf("timeline = %q", c)
	}

	// Leaving the worker step tears the VM down; Nexus released the phone.
	if status, body, err := e.c.PostJSON("/v1/items/"+item+"/transition", map[string]any{"transition_id": "trn_df_review",
		"override_work_check": true, "reason": "e2e: no branch"}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("review: status=%d body=%s err=%v", status, body, err)
	}
	eventually(t, "release audit", func() bool { return len(e.audits(t, inst, "remote_device_released")) == 1 })
	eventually(t, "release timeline entry", func() bool { return len(e.timeline(t, item)) >= 2 })
	if c := e.timeline(t, item); len(c) != 2 || !strings.Contains(c[1], "released") {
		t.Errorf("timeline = %q", c)
	}
}

// timeline returns the bodies of the item's system comments.
func (e *deviceEnv) timeline(t *testing.T, item string) []string {
	t.Helper()
	var got []struct {
		Kind string `json:"kind"`
		Body string `json:"body"`
	}
	if status, body, err := e.c.GetJSON("/v1/items/"+item+"/comments", &got); err != nil || status != http.StatusOK {
		t.Fatalf("comments: status=%d body=%s err=%v", status, body, err)
	}
	var out []string
	for _, c := range got {
		if c.Kind == "system" {
			out = append(out, c.Body)
		}
	}
	return out
}

func TestRemoteDevices_ItemFieldWins(t *testing.T) {
	e := newDeviceEnv(t)
	inst := e.instance(t, phoneOfRequester)
	e.start(t, inst, map[string]any{"requester": "kaz",
		"remote_devices": []map[string]any{{"kind": "adb", "owner": "sub-ana", "serial": "ABC"}}})
	eventually(t, "vm create", func() (ok bool) { e.nexus.with(func() { ok = len(e.nexus.bodies) == 1 }); return })
	e.nexus.with(func() {
		if devices, _ := json.Marshal(e.nexus.bodies[0]["remote_devices"]); string(devices) != `[{"kind":"adb","owner":"sub-ana","serial":"ABC"}]` {
			t.Errorf("remote_devices = %s", devices)
		}
	})
}

func TestRemoteDevices_LeasedDeviceWaits(t *testing.T) {
	e := newDeviceEnv(t)
	e.nexus.with(func() { e.nexus.status = http.StatusConflict })
	inst := e.instance(t, phoneOfRequester)
	item := e.start(t, inst, map[string]any{"requester": "kaz"})
	e.state(t, item, "waiting_for_device")
	eventually(t, "waiting notice", func() bool { return len(e.noticesFor(item)) == 1 })
	if n := len(e.audits(t, inst, "worker_spawn_failed")); n != 0 {
		t.Errorf("a busy device failed the start (%d failures)", n)
	}
	if got := e.noticesFor(item); !strings.Contains(got[0], "leased to someone else") {
		t.Errorf("notice = %q", got[0])
	}
}

func TestRemoteDevices_MissingOrDeniedDeviceFails(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e := newDeviceEnv(t)
			e.nexus.with(func() { e.nexus.status = status })
			inst := e.instance(t, phoneOfRequester)
			item := e.start(t, inst, map[string]any{"requester": "kaz"})
			got := e.state(t, item, "spawn_failed")
			if !strings.Contains(got.Error, "remote device") {
				t.Errorf("error = %q", got.Error)
			}
			eventually(t, "failure notice", func() bool { return len(e.noticesFor(item)) == 1 })
			if n := len(e.audits(t, inst, "worker_spawn_failed")); n != 1 {
				t.Errorf("failures = %d", n)
			}
		})
	}
}

func TestRemoteDevices_UnknownRequesterFails(t *testing.T) {
	e := newDeviceEnv(t)
	inst := e.instance(t, phoneOfRequester)
	item := e.start(t, inst, map[string]any{"requester": "nobody"})
	got := e.state(t, item, "spawn_failed")
	if !strings.Contains(got.Error, "requester") {
		t.Errorf("error = %q", got.Error)
	}
	e.nexus.with(func() {
		if len(e.nexus.bodies) != 0 {
			t.Errorf("VM created without an owner: %v", e.nexus.bodies)
		}
	})
}

// newDeviceJobEnv starts Flow against the fake Nexus job API with a short
// device retry delay and creates an item that asks for a phone, at dev.
type deviceJobEnv struct {
	nexus   *nexusJobsFake
	c       *harness.Client
	baseURL string
	instID  string
	itemID  string
	tplID   string
}

func newDeviceJobEnv(t *testing.T) deviceJobEnv {
	t.Helper()
	nexus, nexusURL := newNexusJobsFake(t)
	secretFile := t.TempDir() + "/nexus-webhook-secret"
	if err := writeFile(secretFile, nexusSecret+"\n"); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile,
		"--nexus-device-retry-delay", "200ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	instID := setupNexusInstance(t, c, "nexus-devices")
	var item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{"title": "Device test", "fields": map[string]any{
		"combine_repo": "app", "combine_branch": "feat/x",
		"remote_devices": []map[string]any{{"kind": "adb", "owner": "sub-kaz", "serial": "R5CT"}},
	}}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	c.GetJSON("/v1/instances/"+instID, &tpl)
	return deviceJobEnv{nexus: nexus, c: c, baseURL: env.Daemon.BaseURL(), instID: instID, itemID: item.ID, tplID: tpl.TemplateID}
}

func itemField(c *harness.Client, itemID, name string) any {
	var got struct {
		Fields map[string]any `json:"fields"`
	}
	c.GetJSON("/v1/items/"+itemID, &got)
	return got.Fields[name]
}

func TestRemoteDevices_NexusJobLeasedDeviceRetriedWithoutSync(t *testing.T) {
	e := newDeviceJobEnv(t)
	nexus, c, instID, itemID, tplID := e.nexus, e.c, e.instID, e.itemID, e.tplID
	nexus.with(func() { nexus.refuse = []int{http.StatusConflict, http.StatusConflict} })
	moveItem(t, c, itemID, "start_"+tplID)

	// No `flow items sync`: Flow submits the job again by itself.
	eventually(t, "job submitted after the device is free", func() bool {
		done := false
		nexus.with(func() { done = len(nexus.submitted) == 1 && nexus.refused == 2 })
		return done
	})
	var doc map[string]any
	nexus.with(func() { doc = nexus.submitted[0] })
	devices, _ := json.Marshal(doc["remote_devices"])
	if string(devices) != `[{"kind":"adb","owner":"sub-kaz","serial":"R5CT"}]` || doc["principal"] != "app-dev" {
		t.Fatalf("submitted job = %v", doc)
	}
	eventually(t, "job state recorded", func() bool { return itemField(c, itemID, "nexus_job_state") == "pending" })
	if e := itemField(c, itemID, "last_hook_error"); e != nil && e != "" {
		t.Fatalf("last_hook_error = %v, want none for a device wait", e)
	}
	var failed struct {
		Events []struct{} `json:"events"`
	}
	c.GetJSON("/v1/audit?event_type=nexus_job_submit_failed&workflow_id="+instID, &failed)
	if len(failed.Events) != 0 {
		t.Fatalf("device wait audited as %d submit failures", len(failed.Events))
	}
	eventually(t, "attach audit", func() bool {
		var got struct {
			Events []struct{} `json:"events"`
		}
		c.GetJSON("/v1/audit?event_type=remote_device_attached&workflow_id="+instID, &got)
		return len(got.Events) == 1
	})
}

func TestRemoteDevices_NexusJobMissingOrDeniedDeviceFails(t *testing.T) {
	for _, code := range []int{http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			e := newDeviceJobEnv(t)
			nexus, c, itemID, tplID := e.nexus, e.c, e.itemID, e.tplID
			nexus.with(func() { nexus.refuse = []int{code} })
			moveItem(t, c, itemID, "start_"+tplID)
			eventually(t, "submit failure recorded", func() bool { return itemField(c, itemID, "nexus_job_state") == "submit_failed" })
			if e, _ := itemField(c, itemID, "last_hook_error").(string); e == "" {
				t.Fatal("want a hook error")
			}
			time.Sleep(600 * time.Millisecond) // longer than the device retry delay
			nexus.with(func() {
				if nexus.refused != 1 || len(nexus.submitted) != 0 {
					t.Fatalf("refused = %d submitted = %v, want no retry", nexus.refused, nexus.submitted)
				}
			})
		})
	}
}

func TestRemoteDevices_NexusJobGetsSelectorAndPrincipal(t *testing.T) {
	e := newDeviceJobEnv(t)
	nexus, c, instID, item := e.nexus, e.c, e.instID, struct{ ID string }{e.itemID}
	moveItem(t, c, item.ID, "start_"+e.tplID)

	var doc map[string]any
	nexus.with(func() {
		if len(nexus.submitted) == 1 {
			doc = nexus.submitted[0]
		}
	})
	devices, _ := json.Marshal(doc["remote_devices"])
	if string(devices) != `[{"kind":"adb","owner":"sub-kaz","serial":"R5CT"}]` || doc["principal"] != "app-dev" {
		t.Fatalf("submitted job = %v", doc)
	}
	eventually(t, "attach audit", func() bool {
		var got struct {
			Events []struct{} `json:"events"`
		}
		c.GetJSON("/v1/audit?event_type=remote_device_attached&workflow_id="+instID, &got)
		return len(got.Events) == 1
	})

	job := "flow-" + item.ID + "-1"
	nexus.with(func() { nexus.states[job] = "failed" })
	if status := deliverNexusEvent(t, e.baseURL, nexusSecret, "msg_flow_000000000009", "job.finished",
		map[string]any{"job_id": job, "state": "failed", "error": "exit 1", "error_detail": ""}); status != http.StatusNoContent {
		t.Fatalf("finished: %d", status)
	}
	eventually(t, "release audit", func() bool {
		var got struct {
			Events []struct{} `json:"events"`
		}
		c.GetJSON("/v1/audit?event_type=remote_device_released&workflow_id="+instID, &got)
		return len(got.Events) == 1
	})
}

func writeFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}
