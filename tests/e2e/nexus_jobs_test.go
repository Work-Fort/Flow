// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	nexusv1 "github.com/Work-Fort/Proto/gen/go/workfort/nexus/v1"
	"github.com/Work-Fort/Proto/wire"
	"google.golang.org/protobuf/proto"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// nexusJobsFake is a hand-rolled fake of the Nexus job API Flow uses.
type nexusJobsFake struct {
	mu        sync.Mutex
	submitted []map[string]any
	states    map[string]string
	artifacts map[string][]map[string]any
	files     map[string][]byte
	replays   []string
	cancelled []string // jobs that a cancel was accepted for
	// projects has the hive_project_id each job was submitted with.
	projects map[string]string
	// readers are the subjects who may read jobs over the delegated routes;
	// reads are the delegated reads asked for, as "<operation> <subject>".
	readers []string
	reads   []string
	// noDelegated answers the delegated routes like a Nexus that lacks them.
	noDelegated bool
	// webhook, when set, is the only subscription this node has.
	webhook string
	// refuse is the statuses the next job submits answer with, in order,
	// without taking the job (409: the remote device is leased; 404: no
	// such device; 403: device:use denied).
	refuse  []int
	refused int
	// requests counts everything that Flow asked for.
	requests int
	// download, when set, is told of each download of an artifact, which then waits
	// for another value.
	download chan struct{}
}

func newNexusJobsFake(t *testing.T) (*nexusJobsFake, string) {
	f := &nexusJobsFake{states: map[string]string{}, artifacts: map[string][]map[string]any{}, files: map[string][]byte{}, projects: map[string]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/jobs", func(w http.ResponseWriter, r *http.Request) {
		var doc map[string]any
		if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id, _ := doc["id"].(string)
		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.refuse) > 0 {
			code := f.refuse[0]
			f.refuse = f.refuse[1:]
			f.refused++
			http.Error(w, `{"title":"remote device refused"}`, code)
			return
		}
		if _, ok := f.states[id]; ok {
			http.Error(w, `{"title":"a job with this id already exists; ids are never reused"}`, http.StatusConflict)
			return
		}
		f.submitted = append(f.submitted, doc)
		f.states[id] = "pending"
		f.projects[id], _ = doc["hive_project_id"].(string)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": "pending", "spec": doc, "run": map[string]any{},
			"hive_project_id": f.projects[id], "attempt": 1})
	})
	mux.HandleFunc("GET /v1/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		st, ok := f.states[id]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		run := map[string]any{}
		if arts, ok := f.artifacts[id]; ok {
			run["build"] = map[string]any{"collected": true, "artifacts": arts}
		}
		if st == "failed" {
			run["error_detail"] = "02-compile exited 2"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": st, "error": map[bool]string{true: "step_failed"}[st == "failed"],
			"spec": map[string]any{"build": map[string]any{"profile": "go"}}, "run": run,
			"hive_project_id": f.projects[id], "attempt": 1})
	})
	mux.HandleFunc("POST /v1/jobs/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		switch f.states[id] {
		case "":
			http.Error(w, "not found", http.StatusNotFound)
			return
		case "done", "failed", "cancelled":
			http.Error(w, `{"title":"the job is already finished"}`, http.StatusConflict)
			return
		case "pending":
			f.states[id] = "cancelled"
		}
		f.cancelled = append(f.cancelled, id)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": f.states[id], "spec": map[string]any{"build": map[string]any{"profile": "go"}},
			"run": map[string]any{}, "hive_project_id": f.projects[id], "attempt": 1})
	})
	mux.HandleFunc("GET /v1/jobs/{id}/steps/{step}/log", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("Flow read the log of %s with its own access", r.PathValue("id"))
		http.Error(w, "not found", http.StatusNotFound)
	})
	f.delegatedRoutes(mux)
	mux.HandleFunc("GET /v1/jobs/{id}/artifacts/content", func(w http.ResponseWriter, r *http.Request) {
		if f.download != nil {
			f.download <- struct{}{}
			select {
			case <-f.download:
			case <-r.Context().Done():
				return
			}
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		b, ok := f.files[r.PathValue("id")+"/"+r.URL.Query().Get("name")]
		if !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("POST /v1/admin/webhooks/{id}/replay", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.webhook != "" && f.webhook != r.PathValue("id") {
			http.Error(w, `{"title":"no such webhook"}`, http.StatusNotFound)
			return
		}
		f.replays = append(f.replays, r.PathValue("id")+"@"+r.URL.Query().Get("after"))
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"queued":0}`))
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.with(func() { f.requests++ })
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

// delegatedRoutes are the reads Nexus answers for a viewer that Flow names.
func (f *nexusJobsFake) delegatedRoutes(mux *http.ServeMux) {
	handle := func(op string, in proto.Message, answer func(w http.ResponseWriter, id string)) {
		mux.HandleFunc("POST /v1/delegated/jobs/{id}/"+op, func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			defer f.mu.Unlock()
			body, err := io.ReadAll(r.Body)
			proto.Reset(in)
			if err != nil || wire.Unmarshal(body, in) != nil {
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			dc := in.(interface {
				GetContext() *nexusv1.DelegatedJobReadContext
			}).GetContext()
			id := r.PathValue("id")
			f.reads = append(f.reads, op+" "+dc.GetActorSubject())
			switch {
			case f.noDelegated:
				http.Error(w, "404 page not found", http.StatusNotFound)
			case dc.GetJobId() != id || dc.GetHiveProjectId() == "" || dc.GetHiveProjectId() != f.projects[id] || dc.GetAttempt() != 1 ||
				dc.GetActorIssuer() == "" || !slices.Contains(f.readers, dc.GetActorSubject()):
				http.Error(w, "forbidden", http.StatusForbidden)
			default:
				answer(w, id)
			}
		})
	}
	handle("read", &nexusv1.DelegatedJobReadRequest{}, func(w http.ResponseWriter, id string) {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "state": f.states[id], "hive_project_id": f.projects[id], "attempt": 1,
			"run": map[string]any{"build": map[string]any{"collected": true, "artifacts": f.artifacts[id]}}})
	})
	logReq := &nexusv1.DelegatedJobLogRequest{}
	handle("log", logReq, func(w http.ResponseWriter, _ string) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "log of %s, tail %d\n", logReq.GetStep(), logReq.GetTail())
	})
	artReq := &nexusv1.DelegatedJobArtifactLinkRequest{}
	handle("artifact", artReq, func(w http.ResponseWriter, id string) {
		for _, a := range f.artifacts[id] {
			if a["name"] == artReq.GetName() {
				_ = json.NewEncoder(w).Encode(map[string]any{"name": a["name"], "sha256": a["sha256"], "bytes": fmt.Sprint(a["bytes"]),
					"url": "https://storage.example/" + id + "?sig=signed-e2e", "expires_at": time.Now().Add(time.Minute).UTC().Format(time.RFC3339)})
				return
			}
		}
		http.Error(w, "forbidden", http.StatusForbidden)
	})
}

func (f *nexusJobsFake) with(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

// addArtifact stores a file of a job and returns its event record.
func (f *nexusJobsFake) addArtifact(job, name string, content []byte) map[string]any {
	sum := sha256.Sum256(content)
	a := map[string]any{"name": name, "bytes": len(content), "sha256": hex.EncodeToString(sum[:])}
	f.with(func() {
		f.files[job+"/"+name] = content
		f.artifacts[job] = append(f.artifacts[job], a)
	})
	return a
}

// protoJSONArtifact is a as Nexus's events have it: ProtoJSON writes 64-bit
// integers as strings.
func protoJSONArtifact(a map[string]any) map[string]any {
	return map[string]any{"name": a["name"], "bytes": fmt.Sprint(a["bytes"]), "sha256": a["sha256"]}
}

// nexusSecret is a whsec_ secret of 24 bytes.
var nexusSecret = "whsec_" + base64.StdEncoding.EncodeToString([]byte("flow-e2e-nexus-secret-24"))

// deliverNexusEvent signs and posts a Nexus job event as Nexus does.
func deliverNexusEvent(t *testing.T, flowURL, secret, id, typ string, data map[string]any) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"type": typ, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "data": data})
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	key, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + ts + "."))
	mac.Write(body)
	req, _ := http.NewRequest(http.MethodPost, flowURL+"/v1/webhooks/nexus", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("webhook-id", id)
	req.Header.Set("webhook-timestamp", ts)
	req.Header.Set("webhook-signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("deliver %s: %v", typ, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// setupNexusInstance creates a template dev -> build (submits a Nexus job)
// -> ok | bad, an instance and an item at dev.
func setupNexusInstance(t *testing.T, c *harness.Client, name string) (instID string) {
	t.Helper()
	var tpl struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/templates", map[string]any{"name": name}, &tpl); err != nil || status != http.StatusCreated {
		t.Fatalf("create template: %d %s %v", status, body, err)
	}
	p := func(id string) string { return id + "_" + tpl.ID }
	patch := map[string]any{
		"steps": []map[string]any{
			{"id": p("dev"), "key": "dev", "name": "Dev", "type": "task", "position": 0},
			{"id": p("build"), "key": "build", "name": "Build", "type": "task", "position": 1},
			{"id": p("ok"), "key": "ok", "name": "OK", "type": "task", "position": 2},
			{"id": p("bad"), "key": "bad", "name": "Bad", "type": "task", "position": 3},
		},
		"transitions": []map[string]any{
			{"id": p("start"), "key": "start_build", "name": "Build", "from_step_id": p("dev"), "to_step_id": p("build")},
			{"id": p("pass"), "key": "build_ok", "name": "Pass", "from_step_id": p("build"), "to_step_id": p("ok"),
				"guard": `actor.agent_id == "system:nexus"`},
			{"id": p("fail"), "key": "build_failed", "name": "Fail", "from_step_id": p("build"), "to_step_id": p("bad")},
		},
		"integration_hooks": []map[string]any{{
			"id": p("hook"), "transition_id": p("start"), "event": "transition", "adapter_type": "nexus", "action": "submit_job",
			"config": map[string]any{
				"job":        map[string]any{"build": map[string]any{"profile": "go", "repo": "app", "ref": "{{field.combine_branch}}"}},
				"on_success": "build_ok", "on_failure": "build_failed", "artifacts": map[string]any{"include_defaults": true},
			},
		}},
	}
	if status, body, err := c.PatchJSON("/v1/templates/"+tpl.ID, patch, nil); err != nil || status != http.StatusOK {
		t.Fatalf("patch template: %d %s %v", status, body, err)
	}
	var inst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": tpl.ID, "team_id": "team-eng", "name": name,
		"integration_configs": []map[string]any{
			{"adapter_type": "nexus", "config": map[string]any{"owner": "flow"}},
			{"adapter_type": "runtime", "config": map[string]any{"notify_mentions": []string{"app-lead"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: %d %s %v", status, body, err)
	}
	return inst.ID
}

// createHiveProject creates a project and restarts the daemon with a Hive project
// for it: without one, Flow submits none of its Nexus jobs.
func createHiveProject(t *testing.T, env *harness.Env, c *harness.Client, key string) {
	t.Helper()
	var p struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/projects", map[string]any{"name": key, "key": key, "channel_name": "#" + key}, &p); err != nil || status != http.StatusCreated {
		t.Fatalf("create project: %d %s %v", status, body, err)
	}
	env.Daemon.Restart(t, "--nexus-hive-projects", p.ID+"=prj_hive_"+key)
}

func createNexusItem(t *testing.T, c *harness.Client, instID string) string {
	t.Helper()
	var item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances/"+instID+"/items", map[string]any{
		"title": "Release build", "fields": map[string]any{"notify_channel": "builds", "combine_branch": "feat/x"},
	}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}
	return item.ID
}

func itemStepKey(t *testing.T, c *harness.Client, id string) (step string, fields map[string]any) {
	t.Helper()
	var w struct {
		CurrentStepID string         `json:"current_step_id"`
		Fields        map[string]any `json:"fields"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+id, &w); err != nil || status != http.StatusOK {
		t.Fatalf("get item: %d %s %v", status, body, err)
	}
	return strings.SplitN(w.CurrentStepID, "_", 2)[0], w.Fields
}

func TestNexusJobs_RunAndDeliver(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))
	flow := env.Daemon.BaseURL()

	instID := setupNexusInstance(t, c, "nexus-e2e")
	itemID := createNexusItem(t, c, instID)
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	c.GetJSON("/v1/instances/"+instID, &tpl)
	moveItem(t, c, itemID, "start_"+tpl.TemplateID)

	job := "flow-" + itemID + "-1"
	var doc map[string]any
	nexus.with(func() {
		if len(nexus.submitted) == 1 {
			doc = nexus.submitted[0]
		}
	})
	labels, _ := doc["labels"].(map[string]any)
	build, _ := doc["build"].(map[string]any)
	if doc["id"] != job || doc["owner"] != "flow" || labels["flow.item"] != itemID || labels["flow.instance"] != instID || build["ref"] != "feat/x" {
		t.Fatalf("submitted job = %v", doc)
	}

	// Unsigned and unknown deliveries are refused; the receiver is public.
	if status := deliverNexusEvent(t, flow, "whsec_"+base64.StdEncoding.EncodeToString([]byte("not-the-secret-not-the-secret")),
		"msg_flow_000000000001", "job.started", map[string]any{"job_id": job, "state": "running"}); status != http.StatusUnauthorized {
		t.Fatalf("wrong secret: %d", status)
	}

	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "job.started", map[string]any{"job_id": job, "state": "running"}); status != http.StatusNoContent {
		t.Fatalf("started: %d", status)
	}
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000001", "job.started", map[string]any{"job_id": job, "state": "running"}); status != http.StatusOK {
		t.Fatalf("repeated started: %d, want 200", status)
	}
	if _, fields := itemStepKey(t, c, itemID); fields["nexus_job_state"] != "running" || fields["nexus_job_id"] != job {
		t.Fatalf("item fields = %v", fields)
	}

	report := nexus.addArtifact(job, "report.txt", []byte("12 tests passed\n"))
	binary := nexus.addArtifact(job, "bin/app", append([]byte{0x7f, 'E', 'L', 'F'}, make([]byte, 100)...))
	links := map[string]any{"api": "https://nexus.example/v1/jobs/" + job, "web": "https://nexus.example/#/job/" + job}
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000002", "job.artifacts_ready",
		map[string]any{"job_id": job, "state": "collecting", "links": links, "artifacts": []any{protoJSONArtifact(report), protoJSONArtifact(binary)}}); status != http.StatusNoContent {
		t.Fatalf("artifacts_ready: %d", status)
	}
	nexus.with(func() { nexus.states[job] = "done" })
	if status := deliverNexusEvent(t, flow, nexusSecret, "msg_flow_000000000003", "job.finished",
		map[string]any{"job_id": job, "state": "done", "links": links, "error": "", "error_detail": ""}); status != http.StatusNoContent {
		t.Fatalf("finished: %d", status)
	}
	eventually(t, "the item to move on", func() bool { step, _ := itemStepKey(t, c, itemID); return step == "ok" })

	msgs := env.Sharkfin.Messages()
	ups := env.Sharkfin.Uploads()
	if len(msgs) != 2 || len(ups) != 1 || ups[0].Channel != "builds" || ups[0].Filename != "report.txt" || string(ups[0].Body) != "12 tests passed\n" {
		t.Fatalf("messages = %+v, uploads = %+v", msgs, ups)
	}
	if m := msgs[0]; m.Channel != "builds" || !slices.Equal(m.AttachmentIDs, []string{ups[0].ID}) ||
		!strings.Contains(m.Body, "1 not attached") || !strings.Contains(m.Body, "`flow jobs artifacts "+job+" --item "+itemID+" -o DIR`") ||
		strings.Contains(m.Body, "bin/app") || strings.Contains(m.Body, "/media/") {
		t.Fatalf("artifacts message = %+v", m)
	}
	if m := msgs[1]; m.Channel != "builds" || !slices.Equal(m.Mentions, []string{"app-lead"}) ||
		!strings.Contains(m.Body, "✅ Nexus job "+job+" for "+itemID) || strings.Contains(m.Body, "nexus.example") {
		t.Fatalf("result message = %+v", m)
	}

	// After a restart Flow asks for what it missed after the last event.
	env.Daemon.Restart(t)
	eventually(t, "the replay", func() bool {
		var r []string
		nexus.with(func() { r = slices.Clone(nexus.replays) })
		return slices.Equal(r, []string{"wh_flow@msg_flow_000000000003"})
	})

	// A job whose end Flow never heard of is repaired with sync.
	item2 := createNexusItem(t, c, instID)
	moveItem(t, c, item2, "start_"+tpl.TemplateID)
	nexus.with(func() { nexus.states["flow-"+item2+"-1"] = "failed" })
	var res struct {
		Transitioned bool `json:"transitioned"`
		NexusJobs    []struct {
			JobID string `json:"job_id"`
			State string `json:"state"`
		} `json:"nexus_jobs"`
	}
	status, body, err := c.PostJSON("/v1/items/"+item2+"/sync", nil, &res)
	if err != nil || status != http.StatusOK {
		t.Fatalf("sync: %d %s %v", status, body, err)
	}
	if !res.Transitioned || len(res.NexusJobs) != 1 || res.NexusJobs[0].State != "failed" || strings.Contains(string(body), "step_failed") || strings.Contains(string(body), "02-compile") {
		t.Fatalf("sync = %s", body)
	}
	if step, _ := itemStepKey(t, c, item2); step != "bad" {
		t.Fatalf("item2 at %s, want bad", step)
	}
}

// Two Nexus nodes with a subscription each: Flow takes and deduplicates the
// events of both, but believes only the job's own node about it. It asks each
// node for a replay of its own subscription, once replays from it are approved:
// the first start only approves those from nodes that take jobs.
func TestNexusJobs_TwoSubscriptions(t *testing.T) {
	nodeA, urlA := newNexusJobsFake(t)
	nodeB, urlB := newNexusJobsFake(t)
	nodeA.webhook, nodeB.webhook = "wh_a", "wh_b"
	secretB := "whsec_" + base64.StdEncoding.EncodeToString([]byte("flow-e2e-nexus-secret-of-b"))
	dir := t.TempDir()
	write := func(name, secret string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := harness.NewEnv(t, nexusAdmins(t, "dev"), harness.WithEnvExtraArgs(
		"--nexus-jobs-url", urlA, "--nexus-urls", urlA+","+urlB,
		"--nexus-webhook-id", "wh_a", "--nexus-webhook-id", "wh_b",
		"--nexus-webhook-secret-file", write("shared", nexusSecret), "--nexus-webhook-secret-file", "wh_b="+write("b", secretB)))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))
	flow := env.Daemon.BaseURL()

	instID := setupNexusInstance(t, c, "nexus-two-nodes")
	itemID := createNexusItem(t, c, instID)
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	c.GetJSON("/v1/instances/"+instID, &tpl)
	moveItem(t, c, itemID, "start_"+tpl.TemplateID)
	job := "flow-" + itemID + "-1"

	running := map[string]any{"job_id": job, "state": "running"}
	done := map[string]any{"job_id": job, "state": "done", "error": "", "error_detail": ""}
	// Node B can't end a job of node A.
	nodeA.with(func() { nodeA.states[job] = "running" })
	if status := deliverNexusEvent(t, flow, secretB, "msg_b_000000000008", "job.finished", map[string]any{"job_id": job, "state": "failed"}); status != http.StatusNoContent {
		t.Fatalf("node B about a job of node A: %d", status)
	}
	if step, fields := itemStepKey(t, c, itemID); step != "build" || fields["nexus_job_state"] != "running" {
		t.Fatalf("after an event of another node: at %s, %v", step, fields)
	}
	nodeA.with(func() { nodeA.states[job] = "done" })
	for _, d := range []struct {
		name, secret, id, typ string
		data                  map[string]any
		want                  int
	}{
		{"node A", nexusSecret, "msg_a_000000000004", "job.started", running, http.StatusNoContent},
		{"node A again", nexusSecret, "msg_a_000000000004", "job.started", running, http.StatusOK},
		{"node B", secretB, "msg_b_000000000009", "job.finished", done, http.StatusNoContent},
		{"node B again", secretB, "msg_b_000000000009", "job.finished", done, http.StatusOK},
		{"node B with A's secret", nexusSecret, "msg_b_000000000010", "job.started", running, http.StatusUnauthorized},
		{"unknown subscription", nexusSecret, "msg_c_000000000001", "job.started", running, http.StatusUnprocessableEntity},
	} {
		if status := deliverNexusEvent(t, flow, d.secret, d.id, d.typ, d.data); status != d.want {
			t.Fatalf("%s: %d, want %d", d.name, status, d.want)
		}
	}
	eventually(t, "the item to move on", func() bool { step, _ := itemStepKey(t, c, itemID); return step == "ok" })

	env.Daemon.Restart(t)
	eventually(t, "the replay of node A", func() bool {
		var a []string
		nodeA.with(func() { a = slices.Clone(nodeA.replays) })
		return slices.Equal(a, []string{"wh_a@msg_a_000000000004"})
	})
	replayB := func(b blockedUse) bool { return b.URL == urlB && b.Purpose == "NEXUS_PURPOSE_WEBHOOK_REPLAY" }
	if o := getOrigins(t, c); !slices.ContainsFunc(o.Blocked, replayB) {
		t.Fatalf("replays from node B are not shown as unavailable: %+v", o.Blocked)
	}
	nodeB.with(func() {
		if len(nodeB.replays) != 0 {
			t.Fatalf("node B was asked without an approval: %v", nodeB.replays)
		}
	})
	if o := changeOrigins(t, c, "add", urlB, "NEXUS_PURPOSE_WEBHOOK_REPLAY"); slices.ContainsFunc(o.Blocked, replayB) {
		t.Fatalf("still unavailable: %+v", o.Blocked)
	}
	nodeA.with(func() { nodeA.replays = nil })
	env.Daemon.Restart(t)
	eventually(t, "both replays", func() bool {
		var a, b []string
		nodeA.with(func() { a = slices.Clone(nodeA.replays) })
		nodeB.with(func() { b = slices.Clone(nodeB.replays) })
		return slices.Equal(a, []string{"wh_a@msg_a_000000000004"}) && slices.Equal(b, []string{"wh_b@msg_b_000000000009"})
	})
}

func TestNexusJobs_ReceiverNotConfigured(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, "msg_flow_000000000001", "job.started",
		map[string]any{"job_id": "x", "state": "running"}); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", status)
	}
}

func TestNexusJobs_SubmitFailurePostsOneNotice(t *testing.T) {
	nexus, nexusURL := newNexusJobsFake(t)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t, harness.WithEnvExtraArgs(
		"--nexus-jobs-url", nexusURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))

	instID := setupNexusInstance(t, c, "nexus-submit-failed")
	itemID := createNexusItem(t, c, instID)
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	c.GetJSON("/v1/instances/"+instID, &tpl)
	job := "flow-" + itemID + "-1"
	notices := func() []harness.SharkfinMessage {
		var out []harness.SharkfinMessage
		for _, m := range env.Sharkfin.Messages() {
			if strings.Contains(m.Body, "was not submitted") {
				out = append(out, m)
			}
		}
		return out
	}

	// Nexus refuses the job, then refuses it again on sync.
	nexus.with(func() { nexus.refuse = []int{http.StatusUnprocessableEntity, http.StatusUnprocessableEntity} })
	moveItem(t, c, itemID, "start_"+tpl.TemplateID)
	eventually(t, "the notice", func() bool { return len(notices()) == 1 })
	m := notices()[0]
	if m.Channel != "builds" || !slices.Equal(m.Mentions, []string{"app-lead"}) ||
		!strings.Contains(m.Body, "Nexus job "+job+" for "+itemID+" (Release build)") ||
		!strings.Contains(m.Body, "flow items sync "+itemID) || !strings.Contains(m.Body, "stays at its step") {
		t.Fatalf("notice = %+v", m)
	}
	if step, f := itemStepKey(t, c, itemID); step != "build" || f["nexus_job_state"] != "submit_failed" {
		t.Fatalf("item at %s %v, want build with submit_failed", step, f)
	}

	if status, body, err := c.PostJSON("/v1/items/"+itemID+"/sync", nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("sync: %d %s %v", status, body, err)
	}
	nexus.with(func() {
		if nexus.refused != 2 {
			t.Fatalf("refused = %d, want the sync to submit again", nexus.refused)
		}
	})
	if n := notices(); len(n) != 1 {
		t.Fatalf("notices after a failing sync = %d, want 1", len(n))
	}

	// The next sync submits it; no further notice.
	if status, body, err := c.PostJSON("/v1/items/"+itemID+"/sync", nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("sync: %d %s %v", status, body, err)
	}
	if _, f := itemStepKey(t, c, itemID); f["nexus_job_state"] != "pending" {
		t.Fatalf("fields = %v", f)
	}
	if n := notices(); len(n) != 1 {
		t.Fatalf("notices = %d, want 1", len(n))
	}
}
