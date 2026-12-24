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
	"strings"
	"testing"

	flowv1 "github.com/Work-Fort/Proto/gen/go/workfort/flow/v1"
	"github.com/Work-Fort/Proto/wire"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

// TestWorkerJobs follows a job of an item's worker: only that worker starts it,
// only on the pushed commit, a repeated request starts no second one, and the
// result, log and artifact are readable while the item stays where it is. The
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
		if status, j, body := run(worker, nil); status != http.StatusCreated || j.GetJobId() != id || j.GetProfile() != "app-test-xl" || j.GetCommit() != tip || j.GetEnded() {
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
	if err := wire.Unmarshal(body, &j); err != nil || status != http.StatusOK || !j.GetEnded() || !j.GetSucceeded() || !j.GetArtifactsKnown() ||
		len(j.GetArtifacts()) != 1 || j.GetArtifacts()[0].GetBytes() != 10 {
		t.Fatalf("job: %d %s, %v", status, body, err)
	}
	var list flowv1.ListWorkerJobsResponse
	if status, _, body := call(worker, http.MethodGet, "", nil); status != http.StatusOK || wire.Unmarshal(body, &list) != nil || len(list.GetJobs()) != 1 || list.GetJobs()[0].GetJobId() != id {
		t.Fatalf("list: %d %s", status, body)
	}
	if status, h, body := call(worker, http.MethodGet, "/"+id+"/log?tail=7", nil); status != http.StatusOK || string(body) != "log of last, tail 7\n" || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
		t.Fatalf("log: %d %v %s", status, h, body)
	}
	if status, h, body := call(worker, http.MethodGet, "/"+id+"/artifact?name=report.txt", nil); status != http.StatusOK || string(body) != "12 passed\n" || h.Get("X-Flow-Artifact-Sha256") != j.GetArtifacts()[0].GetSha256() {
		t.Fatalf("artifact: %d %v %s", status, h, body)
	}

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
