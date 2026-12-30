// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWorkerJobs follows a job of an item's worker: only that worker starts it,
// only on the pushed commit, a repeated request starts no second one, and only
// the outcome is readable while the item stays where it is. The
// worker is up before Nexus has answered Flow's start of its VM.
func TestWorkerJobs(t *testing.T) {
	vms := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}, starting: make(chan struct{})}
	vmSrv := httptest.NewServer(vms)
	t.Cleanup(vmSrv.Close)
	repo := harness.NewGitRepo(t, "app")
	tip := repo.Commit(t, "feat/x", "refs/heads/master", "work")
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	jobs, jobsURL := newNexusJobsFake(t)
	secretFile := filepath.Join(t.TempDir(), "nexus-webhook-secret")
	if err := os.WriteFile(secretFile, []byte(nexusSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+vmSrv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--combine-url", combine.URL,
			"--nexus-jobs-url", jobsURL, "--nexus-webhook-id", "wh_flow", "--nexus-webhook-secret-file", secretFile))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	worker := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "app-dev", "preferred_username": "app-dev", "type": "agent"})
	stranger := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "other-dev", "preferred_username": "other-dev", "type": "agent"})

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s",
				"worker_identity": []string{"app-dev"}, "job_profiles": []any{map[string]any{"name": "app-test", "large": "app-test-xl"}}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Build me", "fields": map[string]any{"combine_branch": "feat/x"}}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	vms.workerVM(t)
	attempts, _, _ := vms.snapshot()

	call := func(token, method, path string, body []byte) (int, http.Header, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, env.Daemon.BaseURL()+"/v1/items/"+item.ID+"/jobs"+path, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, b
	}
	run := func(token string, change func(*flowv1.RunWorkerJobRequest)) (int, *flowv1.WorkerJob, string) {
		t.Helper()
		req := &flowv1.RunWorkerJobRequest{Commands: []string{"go vet ./...", "go test ./..."}, Commit: tip,
			Env: map[string]string{"GOFLAGS": "-race"}, Large: true, SpawnAttemptId: attempts[0], IdempotencyKey: "k1"}
		if change != nil {
			change(req)
		}
		raw, err := wire.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		status, _, body := call(token, http.MethodPost, "", raw)
		var j flowv1.WorkerJob
		if status == http.StatusCreated {
			if err := wire.Unmarshal(body, &j); err != nil {
				t.Fatalf("answer is not a WorkerJob: %v: %s", err, body)
			}
		}
		return status, &j, string(body)
	}

	for name, tc := range map[string]struct {
		token  string
		change func(*flowv1.RunWorkerJobRequest)
		want   int
	}{
		"another agent":   {stranger, nil, http.StatusForbidden},
		"an old worker":   {worker, func(r *flowv1.RunWorkerJobRequest) { r.SpawnAttemptId = "spa_old" }, http.StatusForbidden},
		"unpushed commit": {worker, func(r *flowv1.RunWorkerJobRequest) { r.Commit = strings.Repeat("a", 40) }, http.StatusBadRequest},
	} {
		if status, _, body := run(tc.token, tc.change); status != tc.want {
			t.Errorf("%s: %d %s, want %d", name, status, body, tc.want)
		}
	}

	id := "flow-" + item.ID + "-1"
	for range 2 {
		if status, j, body := run(worker, nil); status != http.StatusCreated || j.GetJobId() != id || j.GetProfile() != "" || j.GetCommit() != "" || j.GetEnded() {
			t.Fatalf("run: %d %s", status, body)
		}
	}
	close(vms.starting)
	if status, _, body := run(worker, func(r *flowv1.RunWorkerJobRequest) { r.Large = false }); status != http.StatusConflict {
		t.Fatalf("another request with the key: %d %s", status, body)
	}
	var submitted []map[string]any
	jobs.with(func() { submitted = append(submitted, jobs.submitted...) })
	if len(submitted) != 1 {
		t.Fatalf("submitted = %v, want one job", submitted)
	}
	build, _ := submitted[0]["build"].(map[string]any)
	params, _ := build["params"].(map[string]any)
	var enc strings.Builder
	for i := 1; i <= len(params); i++ {
		s, _ := params[fmt.Sprintf("script%d", i)].(string)
		enc.WriteString(s)
	}
	script, err := base64.StdEncoding.DecodeString(enc.String())
	if err != nil || submitted[0]["id"] != id || build["repo"] != "app" || build["ref"] != tip || build["profile"] != "app-test-xl" ||
		!strings.Contains(string(script), "export GOFLAGS='-race'\n") || !strings.Contains(string(script), "\ngo test ./...\n") ||
		strings.Contains(fmt.Sprint(submitted[0])+string(script), attempts[0]) {
		t.Fatalf("submitted = %v, script = %s, %v", submitted[0], script, err)
	}

	jobs.addArtifact(id, "report.txt", []byte("12 passed\n"))
	jobs.with(func() { jobs.states[id] = "done" })
	status, _, body := call(worker, http.MethodGet, "/"+id+"?wait_seconds=5", nil)
	var j flowv1.WorkerJob
	if err := wire.Unmarshal(body, &j); err != nil || status != http.StatusOK || !j.GetEnded() || !j.GetSucceeded() ||
		len(j.GetArtifacts()) != 0 || strings.Contains(string(body), "report.txt") || strings.Contains(string(body), "app-test") {
		t.Fatalf("job: %d %s, %v", status, body, err)
	}
	var list flowv1.ListWorkerJobsResponse
	if status, _, body := call(worker, http.MethodGet, "", nil); status != http.StatusOK || wire.Unmarshal(body, &list) != nil || len(list.GetJobs()) != 1 || list.GetJobs()[0].GetJobId() != id {
		t.Fatalf("list: %d %s", status, body)
	}
	// The instance has no project, so nobody's access can be checked: neither the
	// worker nor a person gets more than the outcome, and Nexus is not asked.
	jobs.with(func() { jobs.readers = []string{"usr-dev", "app-dev"} })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	for _, token := range []string{worker, person} {
		for _, path := range []string{"/details", "/log?tail=7", "/artifact?name=report.txt"} {
			if status, _, body := call(token, http.MethodGet, "/"+id+path, nil); status != http.StatusForbidden || strings.Contains(string(body), "sig=") {
				t.Errorf("%s: %d %s, want 403", path, status, body)
			}
		}
	}
	jobs.with(func() {
		if len(jobs.reads) != 0 {
			t.Errorf("delegated reads = %v", jobs.reads)
		}
	})

	cancelWorkerJobs(t, jobs, func(key string) string {
		t.Helper()
		status, j, body := run(worker, func(r *flowv1.RunWorkerJobRequest) { r.IdempotencyKey = key })
		if status != http.StatusCreated {
			t.Fatalf("run: %d %s", status, body)
		}
		return j.GetJobId()
	}, func(own bool, job, attempt string) (int, []byte) {
		t.Helper()
		token := worker
		if !own {
			token = stranger
		}
		status, _, body := call(token, http.MethodPost, "/"+job+"/cancel?spawn_attempt_id="+attempt, nil)
		return status, body
	}, attempts[0])

	if status := deliverNexusEvent(t, env.Daemon.BaseURL(), nexusSecret, "msg_flow_000000000001", "job.finished",
		map[string]any{"job_id": id, "state": "done", "error": "", "error_detail": ""}); status != http.StatusNoContent {
		t.Fatalf("finished event: %d", status)
	}
	var now struct {
		CurrentStepID string         `json:"current_step_id"`
		Fields        map[string]any `json:"fields"`
	}
	if status, body, err := c.GetJSON("/v1/items/"+item.ID, &now); err != nil || status != http.StatusOK || now.CurrentStepID != "stp_df_in_progress" || now.Fields["nexus_job_id"] != nil {
		t.Fatalf("item after its worker's job: %d %s %v", status, body, err)
	}
}

// cancelWorkerJobs starts further jobs of the worker and cancels them: only the
// attempt that started a job can, and only under its own item.
func cancelWorkerJobs(t *testing.T, jobs *nexusJobsFake, start func(key string) string, cancel func(own bool, job, attempt string) (int, []byte), attempt string) {
	t.Helper()
	state := func(body []byte) string {
		var j flowv1.WorkerJob
		if err := wire.Unmarshal(body, &j); err != nil {
			t.Fatalf("answer is not a WorkerJob: %v: %s", err, body)
		}
		return j.GetState()
	}
	pending, running := start("k2"), start("k3")
	jobs.with(func() { jobs.states[running] = "running" })
	if status, body := cancel(false, pending, attempt); status != http.StatusForbidden {
		t.Fatalf("another agent cancels: %d %s", status, body)
	}
	if status, body := cancel(true, pending, "spa_old"); status != http.StatusForbidden {
		t.Fatalf("an old worker cancels: %d %s", status, body)
	}
	jobs.with(func() {
		if len(jobs.cancelled) != 0 {
			t.Fatalf("cancelled = %v", jobs.cancelled)
		}
	})
	for range 2 {
		if status, body := cancel(true, pending, attempt); status != http.StatusOK || state(body) != "cancelled" {
			t.Fatalf("cancel a pending job: %d %s", status, body)
		}
	}
	if status, body := cancel(true, running, attempt); status != http.StatusOK || state(body) != "running" {
		t.Fatalf("cancel a running job: %d %s", status, body)
	}
	jobs.with(func() {
		if !slices.Equal(jobs.cancelled, []string{pending, running}) {
			t.Fatalf("cancelled = %v", jobs.cancelled)
		}
		jobs.states[running] = "done" // it ended before Nexus could stop it
	})
	if status, body := cancel(true, running, attempt); status != http.StatusOK || state(body) != "done" {
		t.Fatalf("cancel a finished job: %d %s", status, body)
	}
}

// TestWorkerJobs_Broker: a job profile's nexus_url sends its jobs to a second
// Nexus that the daemon lists for the instance's project. The job is followed
// there, and its events and replays come from that Nexus's own subscription.
// Another project can't send jobs there, by job profile or by hook.
func TestWorkerJobs_Broker(t *testing.T) {
	vms := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}}
	vmSrv := httptest.NewServer(vms)
	t.Cleanup(vmSrv.Close)
	repo := harness.NewGitRepo(t, "app")
	tip := repo.Commit(t, "feat/x", "refs/heads/master", "work")
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	def, defURL := newNexusJobsFake(t)
	broker, brokerURL := newNexusJobsFake(t)
	stranger, strangerURL := newNexusJobsFake(t)
	def.webhook, broker.webhook = "wh_def", "wh_broker"
	brokerSecret := "whsec_" + base64.StdEncoding.EncodeToString([]byte("flow-e2e-nexus-secret-of-broker"))
	dir := t.TempDir()
	write := func(name, secret string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	env := harness.NewEnv(t, nexusAdmins(t, "dev", "peer", "app-dev"),
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+vmSrv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--combine-url", combine.URL,
			"--nexus-webhook-secret-file", write("def", nexusSecret), "--nexus-webhook-secret-file", "wh_broker="+write("broker", brokerSecret)))
	t.Cleanup(func() { env.Cleanup(t) })
	c := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user"))
	worker := harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignClaims(map[string]any{
		"aud": "flow", "sub": "app-dev", "preferred_username": "app-dev", "type": "agent"}))

	project := func(name string) string {
		t.Helper()
		var p struct {
			ID string `json:"id"`
		}
		if status, body, err := c.PostJSON("/v1/projects", map[string]any{"name": name, "channel_name": "#" + name}, &p); err != nil || status != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s err=%v", status, body, err)
		}
		return p.ID
	}
	projectA, projectB := project("project-a"), project("project-b")
	// The daemon's arguments name the project, so it must exist first.
	env.Daemon.Restart(t, "--nexus-hive-projects", projectA+"=prj_hive_a", "--nexus-hive-projects", projectB+"=prj_hive_b")
	servers := map[string]any{"default_nexus_jobs_url": defURL,
		"scoped_nexus_jobs_urls":      map[string]any{"destinations": []map[string]any{{"url": brokerURL + "/", "scopes": []string{projectA}}}},
		"nexus_webhook_subscriptions": map[string]any{"subscriptions": []map[string]any{{"subscription_id": "wh_def"}, {"subscription_id": "wh_broker"}}}}
	changeSettings(t, c, servers, "untrusted_origin")
	for _, u := range []string{defURL, brokerURL} {
		changeOrigins(t, c, "add", u, "NEXUS_PURPOSE_JOBS")
		changeOrigins(t, c, "add", u, "NEXUS_PURPOSE_WEBHOOK_REPLAY")
	}
	changeSettings(t, c, servers, "")

	configs := func(url string) []map[string]any {
		return []map[string]any{
			{"adapter_type": "combine", "config": map[string]any{"repo": "app"}},
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s",
				"worker_identity": []string{"app-dev"}, "job_profiles": []any{"app-test",
					map[string]any{"name": "app-checks", "large": "app-checks-xl", "nexus_url": url}}}},
		}
	}
	create := map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "project_id": projectA, "key": "app", "name": "App"}
	var inst, item struct {
		ID string `json:"id"`
	}
	create["integration_configs"] = configs(strangerURL)
	if status, body, err := c.PostJSON("/v1/instances", create, nil); err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "nexus_url") {
		t.Fatalf("create with an unlisted nexus_url: status=%d body=%s err=%v", status, body, err)
	}
	create["integration_configs"] = configs(brokerURL)
	if status, body, err := c.PostJSON("/v1/instances", create, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PatchJSON("/v1/instances/"+inst.ID, map[string]any{"integration_configs": configs(strangerURL)}, nil); err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("update to an unlisted nexus_url: status=%d body=%s err=%v", status, body, err)
	}
	denied := func(what string, status int, body []byte, err error) {
		t.Helper()
		if err != nil || status != http.StatusForbidden || !strings.Contains(string(body), "nexus_url") {
			t.Fatalf("%s: status=%d body=%s err=%v, want 403", what, status, body, err)
		}
	}
	status, body, err := c.PatchJSON("/v1/instances/"+inst.ID, map[string]any{"project_id": projectB}, nil)
	denied("move to another project", status, body, err)
	other := map[string]any{"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "project_id": projectB, "key": "other", "name": "Other",
		"integration_configs": configs(brokerURL)}
	status, body, err = c.PostJSON("/v1/instances", other, nil)
	denied("create in another project", status, body, err)
	other["integration_configs"] = []map[string]any{{"adapter_type": "nexus", "config": map[string]any{"nexus_url": brokerURL}}}
	status, body, err = c.PostJSON("/v1/instances", other, nil)
	denied("create in another project with a nexus config", status, body, err)
	other["integration_configs"] = []map[string]any{}
	var otherInst struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", other, &otherInst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	status, body, err = c.PatchJSON("/v1/instances/"+otherInst.ID, map[string]any{"integration_configs": configs(brokerURL)}, nil)
	denied("update in another project", status, body, err)
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "Build me", "fields": map[string]any{"combine_branch": "feat/x"}}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	vms.workerVM(t)
	attempts, _, _ := vms.snapshot()

	jobs := "/v1/items/" + item.ID + "/jobs"
	run := func(profile string) string {
		t.Helper()
		status, body, err := worker.PostJSON(jobs, map[string]any{"commands": []string{"go test ./..."}, "commit": tip,
			"profile": profile, "spawnAttemptId": attempts[0]}, nil)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("run %s: %d %s %v", profile, status, body, err)
		}
		var w flowv1.WorkerJob
		if err := wire.Unmarshal(body, &w); err != nil {
			t.Fatal(err)
		}
		return w.GetJobId()
	}
	count := func(f *nexusJobsFake) (n int) {
		f.with(func() { n = len(f.submitted) })
		return n
	}
	id := run("app-checks")
	if count(def) != 0 || count(broker) != 1 {
		t.Fatalf("submitted: default %d, broker %d; want the broker's profile there", count(def), count(broker))
	}
	stopped := run("app-checks")
	if status, body, err := worker.PostJSON(jobs+"/"+stopped+"/cancel?spawn_attempt_id="+attempts[0], nil, nil); err != nil || status != http.StatusOK {
		t.Fatalf("cancel at the broker: %d %s %v", status, body, err)
	}
	broker.with(func() {
		if !slices.Equal(broker.cancelled, []string{stopped}) {
			t.Fatalf("cancelled at the broker = %v", broker.cancelled)
		}
		broker.submitted = broker.submitted[:1]
	})
	run("app-test")
	if count(def) != 1 || count(broker) != 1 {
		t.Fatalf("submitted: default %d, broker %d; want the other profile at the default Nexus", count(def), count(broker))
	}

	// The broker's event settles the job; its files and log are read there.
	broker.addArtifact(id, "report.txt", []byte("12 passed\n"))
	broker.with(func() { broker.states[id] = "done" })
	if status := deliverNexusEvent(t, env.Daemon.BaseURL(), brokerSecret, "msg_broker_000000000001", "job.finished",
		map[string]any{"job_id": id, "state": "done", "error": "", "error_detail": ""}); status != http.StatusNoContent {
		t.Fatalf("finished event: %d", status)
	}
	var j flowv1.WorkerJob
	if status, body, err := worker.GetJSON(jobs+"/"+id+"?wait_seconds=5", nil); err != nil || status != http.StatusOK ||
		wire.Unmarshal(body, &j) != nil || !j.GetSucceeded() || len(j.GetArtifacts()) != 0 {
		t.Fatalf("job: %d %s %v", status, body, err)
	}
	broker.with(func() {
		if got := broker.submitted[0]["hive_project_id"]; got != "prj_hive_a" {
			t.Fatalf("submitted for Hive project %v", got)
		}
	})
	// Nexus decides who reads more, for each person and each call.
	peer := harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-peer", "peer", "Peer", "user"))
	allow := func(subjects ...string) { broker.with(func() { broker.readers = subjects }) }
	details := func(who *harness.Client, want int) {
		t.Helper()
		for path, text := range map[string]string{"/details": "report.txt", "/log?tail=7": "log of last, tail 7\n", "/artifact?name=report.txt": "sig=signed-e2e"} {
			status, body, err := who.GetJSON(jobs+"/"+id+path, nil)
			if err != nil || status != want || strings.Contains(string(body), text) != (want == http.StatusOK) {
				t.Fatalf("%s: %d %s %v, want %d", path, status, body, err, want)
			}
		}
	}
	allow("usr-dev")
	details(c, http.StatusOK)
	details(peer, http.StatusForbidden)
	details(worker, http.StatusForbidden) // an agent's OIDC token is no agent credential
	// The lead changes: the next call counts.
	allow("usr-peer")
	details(c, http.StatusForbidden)
	details(peer, http.StatusOK)
	// A Nexus without the routes: refused, and Flow reads nothing itself.
	broker.with(func() { broker.noDelegated = true })
	details(peer, http.StatusForbidden)
	broker.with(func() {
		broker.noDelegated = false
		if slices.ContainsFunc(broker.reads, func(r string) bool { return strings.HasSuffix(r, " app-dev") }) {
			t.Fatalf("delegated reads = %v", broker.reads)
		}
	})
	// Another item's path does not lead to the job.
	var foreign struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Other"}, &foreign); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: %d %s %v", status, body, err)
	}
	if status, body, err := peer.GetJSON("/v1/items/"+foreign.ID+"/jobs/"+id+"/details", nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("job of another item: %d %s %v", status, body, err)
	}

	// The job's place is stored: it is still readable after a restart, when
	// each Nexus is asked for a replay of its own subscription.
	env.Daemon.Restart(t)
	eventually(t, "both replays", func() bool {
		var a, b []string
		def.with(func() { a = slices.Clone(def.replays) })
		broker.with(func() { b = slices.Clone(broker.replays) })
		return slices.Equal(a, []string{"wh_def@"}) && slices.Equal(b, []string{"wh_broker@msg_broker_000000000001"})
	})
	details(peer, http.StatusOK)

	// A template's hook is shared: it runs at the broker for the broker's
	// project only.
	hookInst := setupNexusInstance(t, c, "broker-hook")
	var tpl struct {
		TemplateID string `json:"template_id"`
	}
	if status, body, err := c.GetJSON("/v1/instances/"+hookInst, &tpl); err != nil || status != http.StatusOK {
		t.Fatalf("get instance: %d %s %v", status, body, err)
	}
	setHook := func(url string) (int, []byte, error) {
		return c.PatchJSON("/v1/templates/"+tpl.TemplateID, map[string]any{"integration_hooks": []map[string]any{{
			"id": "hook_" + tpl.TemplateID, "transition_id": "start_" + tpl.TemplateID, "event": "transition", "adapter_type": "nexus", "action": "submit_job",
			"config": map[string]any{"nexus_url": url, "job": map[string]any{"build": map[string]any{"profile": "go", "repo": "app", "ref": "x"}}}}}}, nil)
	}
	if status, body, err := setHook(strangerURL); err != nil || status != http.StatusUnprocessableEntity {
		t.Fatalf("hook with an unlisted nexus_url: %d %s %v", status, body, err)
	}
	if status, body, err := setHook(brokerURL); err != nil || status != http.StatusOK {
		t.Fatalf("hook: %d %s %v", status, body, err)
	}
	for _, tc := range []struct {
		project string
		runs    bool
	}{{projectB, false}, {projectA, true}} {
		if status, body, err := c.PatchJSON("/v1/instances/"+hookInst, map[string]any{"project_id": tc.project}, nil); err != nil || status != http.StatusOK {
			t.Fatalf("move instance: %d %s %v", status, body, err)
		}
		nDef, nBroker := count(def), count(broker)
		id := createNexusItem(t, c, hookInst)
		moveItem(t, c, id, "start_"+tpl.TemplateID)
		var hookErr string
		eventually(t, "the hook's result", func() bool {
			_, fields := itemStepKey(t, c, id)
			hookErr, _ = fields["last_hook_error"].(string)
			return hookErr != "" || count(broker) > nBroker
		})
		if refused := strings.Contains(hookErr, "permission denied"); refused == tc.runs || (count(broker) > nBroker) != tc.runs || count(def) != nDef {
			t.Fatalf("hook of project %s: error %q, default %d, broker %d", tc.project, hookErr, count(def)-nDef, count(broker)-nBroker)
		}
	}
	if count(stranger) != 0 {
		t.Fatal("a job went to a Nexus the daemon does not list")
	}
}
