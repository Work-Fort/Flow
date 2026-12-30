// SPDX-License-Identifier: Apache-2.0
package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// jobsServer answers the job endpoints. states are what successive reads of
// the job return; "" answers 502.
type jobsServer struct {
	*httptest.Server
	tok      string
	posted   map[string]any
	keys     []string // idempotency keys of the submits
	refuse   []int    // statuses of the next submits
	states   []string
	artifact string
	badSum   bool
	name     string
	cancels  []string // attempts that asked to cancel the job
}

func newJobsServer(t *testing.T, states ...string) *jobsServer {
	t.Helper()
	s := &jobsServer{states: states, artifact: "hello", name: "out/report.txt"}
	job := func(state string) string {
		return fmt.Sprintf(`{"job_id":"flow-wi_1-1","state":%q,"ended":%t,"succeeded":%t}`, state, state == "done" || state == "failed", state == "done")
	}
	artifact := func() string {
		sum := sha256.Sum256([]byte(s.artifact))
		if s.badSum {
			sum[0]++
		}
		return fmt.Sprintf(`"name":%q,"bytes":"%d","sha256":%q`, s.name, len(s.artifact), hex.EncodeToString(sum[:]))
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/items/wi_1/jobs":
			s.posted = nil
			_ = json.NewDecoder(r.Body).Decode(&s.posted)
			key, _ := s.posted["idempotency_key"].(string)
			delete(s.posted, "idempotency_key")
			s.keys = append(s.keys, key)
			if len(s.refuse) > 0 {
				w.WriteHeader(s.refuse[0])
				s.refuse = s.refuse[1:]
				_, _ = io.WriteString(w, `{"detail":"refused"}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, job("pending"))
		case "GET /v1/items/wi_1/jobs":
			_, _ = io.WriteString(w, `{"jobs":[`+job("done")+"]}")
		case "GET /v1/items/wi_1/jobs/flow-wi_1-1":
			state := s.states[0]
			if len(s.states) > 1 {
				s.states = s.states[1:]
			}
			if state == "" {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = io.WriteString(w, `{"detail":"nexus away"}`)
				return
			}
			_, _ = io.WriteString(w, job(state))
		case "POST /v1/items/wi_1/jobs/flow-wi_1-1/cancel":
			s.cancels = append(s.cancels, r.URL.Query().Get("spawn_attempt_id"))
			_, _ = io.WriteString(w, job(s.states[0]))
		case "GET /v1/items/wi_1/jobs/flow-wi_1-1/log":
			_, _ = io.WriteString(w, "log "+r.URL.RawQuery+"\n")
		case "GET /v1/items/wi_1/jobs/flow-wi_1-1/artifact":
			_, _ = fmt.Fprintf(w, `{%s,"url":"%s/storage?sig=1","expires_at":"2100-01-01T00:00:00Z"}`, artifact(), s.URL)
		case "GET /v1/items/wi_1/jobs/flow-wi_1-1/details":
			_, _ = fmt.Fprintf(w, `{"id":"flow-wi_1-1","state":"done","run":{"build":{"artifacts":[{%s}]}}}`, artifact())
		case "GET /storage":
			if r.Header.Get("Authorization") != "" {
				t.Error("the storage got Flow's credential")
			}
			_, _ = io.WriteString(w, s.artifact)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	s.tok = filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(s.tok, []byte("flk_cli_tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := jobRetryDelay
	jobRetryDelay = time.Millisecond
	t.Cleanup(func() { jobRetryDelay = old })
	t.Setenv("FLOW_WORK_ITEM_ID", "wi_1")
	t.Setenv("FLOW_SPAWN_ATTEMPT_ID", "spa_1")
	return s
}

// jobsRepo makes a repository on branch feat/x the working directory and
// returns its HEAD.
func jobsRepo(t *testing.T) string {
	t.Helper()
	t.Chdir(t.TempDir())
	git := func(args ...string) string {
		out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "feat/x")
	git("commit", "-q", "--allow-empty", "-m", "one")
	return git("rev-parse", "HEAD")
}

func TestCLI_JobsRun(t *testing.T) {
	s := newJobsServer(t, "running", "", "done")
	head := jobsRepo(t)
	out, errOut, err := runCLI(t, s.URL, s.tok, "jobs", "run", "--env", "A=b=c", "--large", "--profile", "web", "go vet ./...", "go test ./...")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	want := map[string]any{"commands": []any{"go vet ./...", "go test ./..."}, "commit": head, "branch": "feat/x",
		"env": map[string]any{"A": "b=c"}, "profile": "web", "large": true, "spawn_attempt_id": "spa_1"}
	if fmt.Sprint(s.posted) != fmt.Sprint(want) {
		t.Fatalf("posted %v, want %v", s.posted, want)
	}
	if !strings.Contains(out, "log tail=100") || !strings.Contains(out, "flow-wi_1-1") ||
		!strings.Contains(errOut, "flow-wi_1-1: running") || strings.Contains(errOut, "warning") {
		t.Fatalf("out:\n%s\nerr:\n%s", out, errOut)
	}
}

// TestCLI_JobsRunRetries: a submit without an answer is repeated with the same
// key, a refused one is not, and each run has its own key.
func TestCLI_JobsRunRetries(t *testing.T) {
	s := newJobsServer(t, "done")
	jobsRepo(t)
	run := func(refuse ...int) error {
		s.keys, s.refuse = nil, refuse
		_, _, err := runCLI(t, s.URL, s.tok, "jobs", "run", "--detach", "true")
		return err
	}
	if err := run(502, 504); err != nil || len(s.keys) != 3 || s.keys[0] == "" || s.keys[0] != s.keys[1] || s.keys[0] != s.keys[2] {
		t.Fatalf("keys = %q, %v", s.keys, err)
	}
	first := s.keys[0]
	if err := run(); err != nil || len(s.keys) != 1 || s.keys[0] == first {
		t.Fatalf("next run: keys = %q, %v", s.keys, err)
	}
	if err := run(409); err == nil || len(s.keys) != 1 {
		t.Fatalf("refused: keys = %q, %v", s.keys, err)
	}
	if err := run(502, 502, 502); err == nil || len(s.keys) != 3 {
		t.Fatalf("server errors: keys = %q, %v", s.keys, err)
	}
}

func TestCLI_JobsRunFails(t *testing.T) {
	s := newJobsServer(t, "failed")
	jobsRepo(t)
	if err := os.WriteFile("new.txt", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, err := runCLI(t, s.URL, s.tok, "jobs", "run", "false")
	if err == nil || !strings.Contains(err.Error(), "flow-wi_1-1 failed") || !strings.Contains(out, "log tail=100") {
		t.Fatalf("err = %v, out:\n%s", err, out)
	}
	if !strings.Contains(errOut, "uncommitted changes are not in the job") {
		t.Fatalf("stderr:\n%s", errOut)
	}
}

func TestCLI_JobsWaitEnds(t *testing.T) {
	s := newJobsServer(t, "running", "")
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "wait", "flow-wi_1-1"); err == nil || !strings.Contains(err.Error(), "nexus away") {
		t.Fatalf("Nexus away: %v", err)
	}
	s = newJobsServer(t, "running")
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "wait", "flow-wi_1-1", "--timeout", "50ms"); err == nil || !strings.Contains(err.Error(), "has not ended") {
		t.Fatalf("timeout: %v", err)
	}
}

func TestCLI_JobsRead(t *testing.T) {
	s := newJobsServer(t, "done")
	dir := t.TempDir()
	for _, tc := range []struct{ args, prints string }{
		{"jobs run --detach --commit HEAD x", "flow jobs wait flow-wi_1-1"},
		{"jobs list", "flow-wi_1-1"},
		{"jobs list --json", `"succeeded": true`},
		{"jobs get flow-wi_1-1", "done"},
		{"jobs details flow-wi_1-1", "out/report.txt"},
		{"jobs get flow-wi_1-1 --json", `"succeeded": true`},
		{"jobs logs flow-wi_1-1 --step 2 --tail 7", "log step=2&tail=7"},
		{"jobs artifacts flow-wi_1-1 -o " + dir, "saved"},
	} {
		if strings.Contains(tc.args, "run") {
			jobsRepo(t)
		}
		out, _, err := runCLI(t, s.URL, s.tok, strings.Fields(tc.args)...)
		if err != nil || !strings.Contains(out, tc.prints) {
			t.Errorf("%s: %v\n%s", tc.args, err, out)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "out", "report.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("artifact = %q, %v", b, err)
	}
	t.Setenv("FLOW_WORK_ITEM_ID", "")
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "list"); err == nil || !strings.Contains(err.Error(), "FLOW_WORK_ITEM_ID") {
		t.Errorf("no work item: %v", err)
	}
}

func TestCLI_JobsCancel(t *testing.T) {
	s := newJobsServer(t, "running")
	out, _, err := runCLI(t, s.URL, s.tok, "jobs", "cancel", "flow-wi_1-1")
	if err != nil || !strings.Contains(out, "being cancelled (running)") || !strings.Contains(out, "flow jobs wait flow-wi_1-1") {
		t.Fatalf("running: %v\n%s", err, out)
	}
	s.states = []string{"done"}
	if out, _, err := runCLI(t, s.URL, s.tok, "jobs", "cancel", "flow-wi_1-1"); err != nil || !strings.Contains(out, "done") || strings.Contains(out, "being cancelled") {
		t.Fatalf("ended: %v\n%s", err, out)
	}
	if out, _, err := runCLI(t, s.URL, s.tok, "jobs", "cancel", "flow-wi_1-1", "--json"); err != nil || !strings.Contains(out, `"state": "done"`) {
		t.Fatalf("json: %v\n%s", err, out)
	}
	t.Setenv("FLOW_SPAWN_ATTEMPT_ID", "")
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "cancel", "flow-wi_1-1"); err == nil || !strings.Contains(err.Error(), "FLOW_SPAWN_ATTEMPT_ID") {
		t.Fatalf("no attempt: %v", err)
	}
	if fmt.Sprint(s.cancels) != "[spa_1 spa_1 spa_1]" {
		t.Fatalf("cancels = %q", s.cancels)
	}
}

func TestCLI_JobsArtifactsRefused(t *testing.T) {
	s := newJobsServer(t, "done")
	dir := t.TempDir()
	s.badSum = true
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "artifacts", "flow-wi_1-1", "-o", dir); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Errorf("wrong checksum: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "out")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	s.badSum, s.name = false, "../evil"
	if _, _, err := runCLI(t, s.URL, s.tok, "jobs", "artifacts", "flow-wi_1-1", "-o", dir); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Errorf("name outside the directory: %v", err)
	}
}
