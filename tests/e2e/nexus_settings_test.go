// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	settingsPath = "/v1/settings/runtime"
	originsPath  = "/v1/settings/nexus-origins"

	forWorkers = "NEXUS_PURPOSE_WORKERS"
	forJobs    = "NEXUS_PURPOSE_JOBS"
	forReplay  = "NEXUS_PURPOSE_WEBHOOK_REPLAY"
)

// nexusAdmins lets users do everything, also change the runtime settings and the
// approved Nexus servers, for which being a bootstrap admin isn't enough.
func nexusAdmins(t *testing.T, users ...string) harness.EnvOption {
	t.Helper()
	names, _ := json.Marshal(users)
	return harness.WithEnvPolicyFile(writePolicy(t, `{"flow": [{"project": "*", "principals": `+string(names)+`, "capabilities": ["*"]}]}`))
}

type nexusOrigin struct {
	URL        string `json:"url"`
	Credential string `json:"credential"`
	Purpose    string `json:"purpose"`
}

type blockedUse struct {
	URL        string `json:"url"`
	Purpose    string `json:"purpose"`
	References int    `json:"blocked_references"`
}

type originsBody struct {
	Origins  []nexusOrigin `json:"origins"`
	Revision string        `json:"revision"`
	InUse    []struct {
		Purpose     string   `json:"purpose"`
		Credentials []string `json:"credentials"`
	} `json:"credentials_in_use"`
	Blocked []blockedUse `json:"blocked"`
}

func (o originsBody) blocks(url, purpose string) (references int, blocked bool) {
	for _, b := range o.Blocked {
		if b.URL == url && b.Purpose == purpose {
			return b.References, true
		}
	}
	return 0, false
}

func getOrigins(t *testing.T, c *harness.Client) (o originsBody) {
	t.Helper()
	if status, body, err := c.GetJSON(originsPath, &o); err != nil || status != http.StatusOK {
		t.Fatalf("get the approved servers: %d %s %v", status, body, err)
	}
	return o
}

// changeOrigins approves url for purpose with all that Flow sends (op "add"), or
// revokes that ("remove").
func changeOrigins(t *testing.T, c *harness.Client, op, url, purpose string) (o originsBody) {
	t.Helper()
	cur := getOrigins(t, c)
	var list []nexusOrigin
	for _, u := range cur.InUse {
		if u.Purpose == purpose {
			for _, cred := range u.Credentials {
				list = append(list, nexusOrigin{url, cred, purpose})
			}
		}
	}
	if len(list) == 0 {
		t.Fatalf("no credential for %s: %+v", purpose, cur)
	}
	if status, body, err := c.PatchJSON(originsPath, map[string]any{"expected_revision": cur.Revision, op: list}, &o); err != nil || status != http.StatusOK {
		t.Fatalf("%s %s for %s: %d %s %v", op, url, purpose, status, body, err)
	}
	return o
}

type nexusSettingsBody struct {
	Settings struct {
		URLs   []string `json:"nexus_urls"`
		Image  string   `json:"nexus_vm_image"`
		Shares []string `json:"nexus_worker_shares"`
		Jobs   string   `json:"default_nexus_jobs_url"`
		Scoped []struct {
			URL    string   `json:"url"`
			Scopes []string `json:"scopes"`
		} `json:"scoped_nexus_jobs_urls"`
		Subscriptions []struct {
			ID string `json:"subscription_id"`
		} `json:"nexus_webhook_subscriptions"`
	} `json:"settings"`
	Saved   string `json:"saved_revision"`
	Applied string `json:"applied_revision"`
	Error   string `json:"apply_error"`
}

func getSettings(t *testing.T, c *harness.Client) (s nexusSettingsBody) {
	t.Helper()
	if status, body, err := c.GetJSON(settingsPath, &s); err != nil || status != http.StatusOK {
		t.Fatalf("get the settings: %d %s %v", status, body, err)
	}
	return s
}

// tryChange changes settings at their current revision.
func tryChange(t *testing.T, c *harness.Client, change map[string]any) (status int, code string, s nexusSettingsBody) {
	t.Helper()
	body := maps.Clone(change)
	body["expected_revision"] = getSettings(t, c).Saved
	status, raw, err := c.PatchJSON(settingsPath, body, &s)
	if err != nil && status == 0 {
		t.Fatal(err)
	}
	var problem struct {
		Code string `json:"code"`
	}
	if status != http.StatusOK {
		_ = json.Unmarshal(raw, &problem)
	}
	return status, problem.Code, s
}

// changeSettings changes settings and wants them in effect, or, unless refused is
// empty, refused with that code.
func changeSettings(t *testing.T, c *harness.Client, change map[string]any, refused string) nexusSettingsBody {
	t.Helper()
	status, code, s := tryChange(t, c, change)
	if refused != "" {
		if status != http.StatusUnprocessableEntity || code != refused {
			t.Fatalf("change %v: %d %q, want 422 %q", change, status, code, refused)
		}
		return s
	}
	if status != http.StatusOK || s.Saved != s.Applied || s.Error != "" {
		t.Fatalf("change %v: %d %q %+v, want it in effect", change, status, code, s)
	}
	return s
}

func urlsPatch(urls ...string) map[string]any {
	return map[string]any{"nexus_urls": map[string]any{"urls": append([]string{}, urls...)}}
}

// countRequests serves h and counts its requests.
func countRequests(t *testing.T, h http.Handler) (url string, n *atomic.Int64) {
	t.Helper()
	n = &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, n
}

func webhookSecretFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(p, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func devClient(env *harness.Env) *harness.Client {
	return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
}

// The nodes for workers change while Flow runs: a new one needs an approval, takes
// workers at once, and none can go while a worker or a config needs it. A cleared
// list stays empty after a restart, whatever the flags say.
func TestNexusSettings_NodesChangeLive(t *testing.T) {
	a, b := &vmNexus{vms: map[string]string{}, logs: "on a\n"}, &vmNexus{vms: map[string]string{}, logs: "on b\n"}
	urlA, _ := countRequests(t, a)
	urlB, askedB := countRequests(t, b)
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+urlA),
		harness.WithEnvExtraArgs("--worker-liveness-interval", "100ms", "--worker-spawn-grace", "0s"))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &nodesEnv{c: devClient(env), a: a, b: b, urls: []string{urlA, urlB}}
	c := e.c

	if s := getSettings(t, c); !slices.Equal(s.Settings.URLs, []string{urlA}) || s.Settings.Image != "e2e-worker" || s.Saved != s.Applied {
		t.Fatalf("seed = %+v", s)
	}
	onA := e.start(t, e.instance(t, "on-a", nil))
	e.runsOn(t, onA, urlA, "on a\n")

	changeSettings(t, c, urlsPatch(urlA, urlB), "untrusted_origin")
	if n := askedB.Load(); n != 0 {
		t.Fatalf("Flow sent %d requests to a server that isn't approved", n)
	}
	changeOrigins(t, c, "add", urlB, forWorkers)
	changeSettings(t, c, urlsPatch(urlA, urlB), "")
	pinned := e.instance(t, "on-b", map[string]any{"node_url": urlB})
	onB := e.start(t, pinned)
	e.runsOn(t, onB, urlB, "on b\n")

	changeSettings(t, c, urlsPatch(urlB), "in_use") // a worker is on a
	changeSettings(t, c, urlsPatch(urlA), "in_use") // a worker is on b, and a config names it
	e.act(t, onA, "stop")
	eventually(t, "the worker on a removed", func() bool { vms, _ := a.counts(); return vms == 0 })
	eventually(t, "node a removed", func() bool { status, _, _ := tryChange(t, c, urlsPatch(urlB)); return status == http.StatusOK })
	e.act(t, onB, "stop")
	eventually(t, "the worker on b removed", func() bool { vms, _ := b.counts(); return vms == 0 })
	changeSettings(t, c, urlsPatch(), "in_use") // the config still names it
	if status, body, err := c.PatchJSON("/v1/instances/"+pinned, map[string]any{"integration_configs": e.configs(nil)}, nil); err != nil || status != http.StatusOK {
		t.Fatalf("unpin: %d %s %v", status, body, err)
	}
	eventually(t, "node b removed", func() bool { status, _, _ := tryChange(t, c, urlsPatch()); return status == http.StatusOK })

	env.Daemon.Restart(t, "--nexus-urls", urlA)
	if s := getSettings(t, c); len(s.Settings.URLs) != 0 || s.Saved != s.Applied || s.Error != "" {
		t.Fatalf("after a restart: %+v, want no nodes", s)
	}
}

// startJob starts a job of a new item of inst, made by setupNexusInstance, and
// returns the IDs of both.
func startJob(t *testing.T, c *harness.Client, inst string) (item, job string) {
	t.Helper()
	item = createNexusItem(t, c, inst)
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	if status, body, err := c.GetJSON("/v1/instances/"+inst, &tpl); err != nil || status != http.StatusOK {
		t.Fatalf("get instance: %d %s %v", status, body, err)
	}
	moveItem(t, c, item, "start_"+tpl.TemplateID)
	return item, "flow-" + item + "-1"
}

// While the server of a job isn't approved, Flow asks it nothing, and an event about
// the job changes nothing, also after a restart. Approved again, Flow asks the
// server and goes by its answer, not by the event.
func TestNexusSettings_RevokedJobServer(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvExtraArgs(
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", webhookSecretFile(t)))
	t.Cleanup(func() { env.Cleanup(t) })
	c, flow := devClient(env), env.Daemon.BaseURL()
	inst := setupNexusInstance(t, c, "revoked")
	item, job := startJob(t, c, inst)

	o := changeOrigins(t, c, "remove", nexusURL, forJobs)
	if refs, blocked := o.blocks(nexusURL, forJobs); !blocked || refs != 1 {
		t.Fatalf("blocked = %+v, want the job's server with one reference", o.Blocked)
	}
	if _, blocked := o.blocks(nexusURL, forReplay); blocked {
		t.Fatalf("revoking the jobs revoked the replays: %+v", o.Blocked)
	}
	if s := getSettings(t, c); s.Saved != s.Applied {
		t.Fatalf("revoking changed the applied revision: %+v", s)
	}
	var asked int
	nexus.with(func() { asked = nexus.requests })
	unchanged := func(when string) {
		t.Helper()
		time.Sleep(300 * time.Millisecond) // give a wrong step a chance to show
		if step, fields := itemStepKey(t, c, item); step != "build" || fields["nexus_job_state"] == "done" {
			t.Fatalf("%s: at %s, %v", when, step, fields)
		}
		if msgs := env.Sharkfin.Messages(); len(msgs) != 0 {
			t.Fatalf("%s: messages %+v", when, msgs)
		}
		nexus.with(func() {
			if nexus.requests != asked {
				t.Fatalf("%s: Flow sent %d requests to a revoked server", when, nexus.requests-asked)
			}
		})
	}
	done := map[string]any{"job_id": job, "state": "done", "error": "", "error_detail": "",
		"sink_receipt": map[string]any{"type": "oci", "ref": "registry.example/app", "digest": "sha256:" + strings.Repeat("a", 64)}}
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "job.finished", done); status != http.StatusNoContent {
		t.Fatalf("event of a blocked job: %d", status)
	}
	unchanged("after the event")
	if status, _, _ := c.PostJSON("/v1/items/"+item+"/sync", nil, nil); status == http.StatusInternalServerError {
		t.Fatalf("sync of a blocked job: %d", status)
	}
	unchanged("after a sync")

	// The replay is still approved; everything about the job isn't.
	changeOrigins(t, c, "remove", nexusURL, forReplay)
	env.Daemon.Restart(t)
	if _, blocked := getOrigins(t, c).blocks(nexusURL, forJobs); !blocked {
		t.Fatal("the restart approved the server again")
	}
	if s := getSettings(t, c); s.Applied == s.Saved || !strings.Contains(s.Error, "default_nexus_jobs_url") || strings.Contains(s.Error, nexusURL) {
		t.Fatalf("after a restart: %+v, want the lag and the setting, without its value", s)
	}
	unchanged("after a restart")

	// In truth the job failed.
	nexus.with(func() { nexus.states[job] = "failed" })
	changeOrigins(t, c, "add", nexusURL, forJobs)
	eventually(t, "the job's own outcome", func() bool { step, _ := itemStepKey(t, c, item); return step == "bad" })
	if _, fields := itemStepKey(t, c, item); strings.Contains(fmt.Sprint(fields), "registry.example") {
		t.Fatalf("the receipt of the dropped event was kept: %v", fields)
	}
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "job.finished", done); status != http.StatusOK {
		t.Fatalf("the dropped event again: %d, want it known", status)
	}
	if s := getSettings(t, c); s.Applied != s.Saved || s.Error != "" {
		t.Fatalf("approved again: %+v", s)
	}
}

// Flow has taken an event and is still reading the job's files when the server is
// revoked: nothing more follows from the event until it is approved again.
func TestNexusSettings_RevokedWhileSettling(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	nexus.download = make(chan struct{})
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvExtraArgs(
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", webhookSecretFile(t)))
	t.Cleanup(func() { env.Cleanup(t) })
	c := devClient(env)
	item, job := startJob(t, c, setupNexusInstance(t, c, "settling"))
	report := nexus.addArtifact(job, "report.txt", []byte("12 tests passed\n"))
	nexus.with(func() { nexus.states[job] = "done" })
	deliver := func(id, typ string, data map[string]any) {
		t.Helper()
		if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, id, typ, data); status != http.StatusNoContent {
			t.Fatalf("%s: %d", typ, status)
		}
	}
	deliver("msg_flow_000000000001", "job.artifacts_ready", map[string]any{"job_id": job, "state": "collecting", "artifacts": []any{protoJSONArtifact(report)}})
	select {
	case <-nexus.download:
	case <-time.After(20 * time.Second):
		t.Fatal("Flow didn't read the file")
	}
	deliver("msg_flow_000000000002", "job.finished", map[string]any{"job_id": job, "state": "done", "error": "", "error_detail": ""})
	changeOrigins(t, c, "remove", nexusURL, forJobs) // ends the download
	time.Sleep(500 * time.Millisecond)
	if step, _ := itemStepKey(t, c, item); step != "build" {
		t.Fatalf("the item went to %s after the server was revoked", step)
	}
	if msgs, ups := env.Sharkfin.Messages(), env.Sharkfin.Uploads(); len(msgs)+len(ups) != 0 {
		t.Fatalf("messages %+v, uploads %+v after the server was revoked", msgs, ups)
	}

	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() { // downloads go through again
		for {
			select {
			case <-nexus.download:
				select {
				case nexus.download <- struct{}{}:
				case <-stop:
					return
				}
			case <-stop:
				return
			}
		}
	}()
	changeOrigins(t, c, "add", nexusURL, forJobs)
	eventually(t, "the item to move on", func() bool { step, _ := itemStepKey(t, c, item); return step == "ok" })
	if ups := env.Sharkfin.Uploads(); len(ups) != 1 || string(ups[0].Body) != "12 tests passed\n" {
		t.Fatalf("uploads = %+v", ups)
	}
}

// Nexus's word about a VM counts for nothing while the worker's node isn't
// approved. Approved again, Flow asks the node.
func TestNexusSettings_RevokedWorkerNode(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	url, asked := countRequests(t, nexus)
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+url),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--hold-confirm-window", "1h", "--hold-stop-poll", "100ms",
			"--nexus-jobs-url", url, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", webhookSecretFile(t)))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := devClient(env)
	e := &nodesEnv{c: c}
	item := e.start(t, e.instance(t, "revoked-node", nil))
	vm := nexus.workerVM(t)
	event := func(id, name string, generation int, status int) {
		t.Helper()
		data := map[string]any{"type": name, "vm_id": vm, "state": name}
		if name != "stopped" {
			data["hold"] = map[string]any{"held": name != "released", "generation": generation, "principal": "somebody"}
		}
		if got := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, id, "vm."+name, data); got != status {
			t.Fatalf("vm.%s: %d, want %d", name, got, status)
		}
	}
	active := func() (h struct {
		Active bool     `json:"active"`
		Hold   holdBody `json:"hold"`
	}) {
		t.Helper()
		if err := json.Unmarshal(expectStatus(t, env, "active", person, "GET", "/v1/holds?target=worker:wkr_"+item+"&active=true", nil, http.StatusOK), &h); err != nil {
			t.Fatal(err)
		}
		return h
	}
	quiet := func(when string) {
		t.Helper()
		before := asked.Load()
		time.Sleep(500 * time.Millisecond) // several polls
		if n := asked.Load() - before; n != 0 {
			t.Fatalf("%s: %d requests to a revoked node", when, n)
		}
	}

	o := changeOrigins(t, c, "remove", url, forWorkers)
	if refs, blocked := o.blocks(url, forWorkers); !blocked || refs == 0 {
		t.Fatalf("blocked = %+v, want the worker's node", o.Blocked)
	}
	event("msg_flow_000000000001", "held", 1, http.StatusNoContent)
	if h := active(); h.Active {
		t.Fatalf("a revoked node held its worker in Flow: %+v", h)
	}
	quiet("after vm.held")

	changeOrigins(t, c, "add", url, forWorkers)
	event("msg_flow_000000000001", "held", 1, http.StatusOK) // known, and not taken up
	if active().Active {
		t.Fatal("the dropped event was taken up later")
	}
	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item, "reason": "look"}, http.StatusCreated))
	eventually(t, "the Nexus hold", func() bool { _, holds, _ := nexus.snapshot(); return len(holds) == 1 })
	nexus.with(func() { nexus.vms[vm] = "paused" })
	event("msg_flow_000000000002", "paused", 1, http.StatusNoContent)
	eventually(t, "paused_unconfirmed", func() bool { return active().Hold.State == "paused_unconfirmed" })
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })

	restart := func() int {
		status, _, err := c.PostJSON("/v1/items/"+item+"/worker/restart", map[string]any{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	changeOrigins(t, c, "remove", url, forWorkers)
	event("msg_flow_000000000003", "stopped", 0, http.StatusNoContent)
	if status := restart(); status < 400 {
		t.Fatalf("restart after the word of a revoked node: %d", status)
	}
	quiet("after vm.stopped")

	// The VM is only paused, whatever the event said.
	changeOrigins(t, c, "add", url, forWorkers)
	time.Sleep(500 * time.Millisecond)
	if status := restart(); status < 400 {
		t.Fatalf("restart while the VM is paused: %d", status)
	}
	nexus.with(func() { nexus.vms[vm] = "stopped" })
	eventually(t, "the restart after the VM read", func() bool { return restart()/100 == 2 })
	eventually(t, "the fresh start", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 2 })
}

// A destination for jobs, its scope and a webhook subscription stay while a job, a
// config or a template's hook needs them.
func TestNexusSettings_JobReferences(t *testing.T) {
	def, defURL := newNexusJobsFake(t)
	broker, brokerURL := newNexusJobsFake(t)
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvExtraArgs(
		"--nexus-jobs-url", defURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", webhookSecretFile(t)))
	t.Cleanup(func() { env.Cleanup(t) })
	c := devClient(env)
	instID := setupNexusInstance(t, c, "references")
	var inst struct {
		TemplateID string `json:"template_id"`
	}
	if status, body, err := c.GetJSON("/v1/instances/"+instID, &inst); err != nil || status != http.StatusOK {
		t.Fatalf("get instance: %d %s %v", status, body, err)
	}
	scoped := func(scopes ...string) map[string]any {
		var list []map[string]any
		if len(scopes) > 0 {
			list = append(list, map[string]any{"url": brokerURL, "scopes": scopes})
		}
		return map[string]any{"scoped_nexus_jobs_urls": map[string]any{"destinations": list}}
	}
	subscriptions := func(ids ...string) map[string]any {
		var list []map[string]any
		for _, id := range ids {
			list = append(list, map[string]any{"subscription_id": id})
		}
		return map[string]any{"nexus_webhook_subscriptions": map[string]any{"subscriptions": list}}
	}

	// A running job at the default server, bound to the subscription.
	item, job := startJob(t, c, instID)
	changeSettings(t, c, map[string]any{"default_nexus_jobs_url": ""}, "in_use")
	changeSettings(t, c, subscriptions(), "in_use")
	changeSettings(t, c, subscriptions("wh_flow", "wh_new"), "")
	changeSettings(t, c, subscriptions("wh_flow"), "")

	changeOrigins(t, c, "add", brokerURL, forJobs)
	changeSettings(t, c, scoped(instID), "")
	// The default moves to the broker; the job doesn't.
	changeSettings(t, c, map[string]any{"default_nexus_jobs_url": brokerURL,
		"scoped_nexus_jobs_urls": map[string]any{"destinations": []map[string]any{{"url": defURL, "scopes": []string{instID}}}}}, "")
	def.with(func() { def.states[job] = "done" })
	if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, "msg_flow_000000000001", "job.finished",
		map[string]any{"job_id": job, "state": "done", "error": "", "error_detail": ""}); status != http.StatusNoContent {
		t.Fatalf("finished: %d", status)
	}
	eventually(t, "the item to move on", func() bool { step, _ := itemStepKey(t, c, item); return step == "ok" })
	eventually(t, "the settings back", func() bool {
		change := scoped(instID)
		change["default_nexus_jobs_url"] = defURL
		status, _, _ := tryChange(t, c, change)
		return status == http.StatusOK
	})

	setHook := func(config map[string]any, want int) {
		t.Helper()
		config["job"] = map[string]any{"build": map[string]any{"profile": "go", "repo": "app", "ref": "x"}}
		if status, body, err := c.PatchJSON("/v1/templates/"+inst.TemplateID, map[string]any{"integration_hooks": []map[string]any{{
			"id": "hook_" + inst.TemplateID, "transition_id": "start_" + inst.TemplateID, "event": "transition", "adapter_type": "nexus", "action": "submit_job",
			"config": config}}}, nil); err != nil || status != want {
			t.Fatalf("hook: %d %s %v, want %d", status, body, err, want)
		}
	}
	setHook(map[string]any{"nexus_url": brokerURL}, http.StatusOK)
	changeSettings(t, c, scoped("ins_other"), "in_use") // the instance needs its scope
	changeSettings(t, c, scoped(), "in_use")
	if status, body, err := c.Do(http.MethodDelete, "/v1/items/"+item, nil, nil); err != nil {
		t.Fatalf("delete item: %d %s %v", status, body, err)
	}
	setHook(map[string]any{}, http.StatusOK)
	changeSettings(t, c, scoped("ins_other"), "")

	// A hook can't name a server that is no longer approved.
	changeOrigins(t, c, "remove", brokerURL, forJobs)
	setHook(map[string]any{"nexus_url": brokerURL}, http.StatusUnprocessableEntity)
	changeSettings(t, c, scoped(), "")

	config := func(cfg map[string]any, want int) {
		t.Helper()
		if status, body, err := c.PatchJSON("/v1/instances/"+instID, map[string]any{"integration_configs": []map[string]any{{"adapter_type": "nexus", "config": cfg}}}, nil); err != nil || status != want {
			t.Fatalf("instance config: %d %s %v, want %d", status, body, err, want)
		}
	}
	changeOrigins(t, c, "add", brokerURL, forJobs)
	changeSettings(t, c, scoped(instID), "")
	config(map[string]any{"nexus_url": brokerURL}, http.StatusOK)
	changeSettings(t, c, scoped(), "in_use")
	config(map[string]any{}, http.StatusOK)
	changeSettings(t, c, scoped(), "")
	config(map[string]any{"nexus_url": brokerURL}, http.StatusUnprocessableEntity)
	broker.with(func() {
		if broker.requests != 0 {
			t.Fatalf("%d requests to the broker, which got no job", broker.requests)
		}
	})
}

// Saving a config that names a node and removing that node at the same time never
// both succeed.
func TestNexusSettings_AdmissionRacesRemoval(t *testing.T) {
	a, b := &vmNexus{vms: map[string]string{}}, &vmNexus{vms: map[string]string{}}
	urlA, _ := countRequests(t, a)
	urlB, _ := countRequests(t, b)
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+urlA+","+urlB))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &nodesEnv{c: devClient(env)}
	inst := e.instance(t, "race", nil)
	configure := func(nodes map[string]any) int {
		status, _, err := e.c.PatchJSON("/v1/instances/"+inst, map[string]any{"integration_configs": e.configs(nodes)}, nil)
		if err != nil && status == 0 {
			t.Error(err)
		}
		return status
	}
	won := map[string]int{}
	for i := range 20 {
		remove := urlsPatch(urlA)
		remove["expected_revision"] = getSettings(t, e.c).Saved
		var saved, removed int
		var wg sync.WaitGroup
		wg.Go(func() {
			if i%2 == 0 {
				time.Sleep(time.Duration(i) * 200 * time.Microsecond)
			}
			saved = configure(map[string]any{"node_url": urlB})
		})
		wg.Go(func() {
			if i%2 == 1 {
				time.Sleep(time.Duration(i) * 200 * time.Microsecond)
			}
			removed, _, _ = e.c.PatchJSON(settingsPath, remove, nil)
		})
		wg.Wait()
		switch {
		case saved == http.StatusOK && removed == http.StatusUnprocessableEntity:
			won["config"]++
		case saved == http.StatusUnprocessableEntity && removed == http.StatusOK:
			won["removal"]++
		default:
			t.Fatalf("round %d: the config got %d and the removal %d, want one of them refused", i, saved, removed)
		}
		if status := configure(nil); status != http.StatusOK {
			t.Fatalf("unpin: %d", status)
		}
		changeSettings(t, e.c, urlsPatch(urlA, urlB), "")
	}
	t.Logf("won: %v", won)
}
