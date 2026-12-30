// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

const (
	traceImage  = "e2e-worker@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	traceOther  = "e2e-worker@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	traceEnvVar = "ADJUTANT_WORKER_TRACE_JSON"
	// secret is a synthetic secret; the tests look for it everywhere.
	secret = "sfk_syntheticsecret0123456789"
)

// recordingNexus is workerNexus that keeps the bodies of VM creations. A Nexus
// that refuses secret files answers like one that does not know the field: with
// a validation error that quotes the request.
type recordingNexus struct {
	*workerNexus
	mu            sync.Mutex
	vms           []string
	starts        int
	refuseSecrets bool
}

func (n *recordingNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(b)))
		n.mu.Lock()
		refuse := n.refuseSecrets && strings.Contains(string(b), "secret_files")
		n.vms = append(n.vms, string(b))
		n.mu.Unlock()
		if refuse {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"detail":"validation failed","errors":[{"message":"unexpected property","location":"body.secret_files","value":` + string(b) + `}]}`))
			return
		}
	}
	if strings.HasPrefix(r.URL.Path, "/v1/vms/") && strings.HasSuffix(r.URL.Path, "/start") {
		n.mu.Lock()
		n.starts++
		n.mu.Unlock()
	}
	n.workerNexus.ServeHTTP(w, r)
}

// startCount is how many VMs were started. Flow stores a VM's trace attempt
// before it starts the VM.
func (n *recordingNexus) startCount() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.starts
}

// createBody is the body of the creation of the nth VM.
func (n *recordingNexus) createBody(i int) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.vms[i]
}

// capabilityOf returns the capability in the nth VM's secret files.
func (n *recordingNexus) capabilityOf(t *testing.T, i int) string {
	t.Helper()
	var body struct {
		SecretFiles []struct {
			Name       string `json:"name"`
			ContentB64 []byte `json:"content_b64"`
			Mode       int    `json:"mode"`
			UID        int    `json:"uid"`
			GID        int    `json:"gid"`
		} `json:"secret_files"`
		OnRestart *string `json:"secret_files_on_restart"`
	}
	if err := json.Unmarshal([]byte(n.createBody(i)), &body); err != nil {
		t.Fatalf("vm body: %v", err)
	}
	if len(body.SecretFiles) != 1 || body.OnRestart != nil {
		t.Fatalf("secret files = %d, on restart %v", len(body.SecretFiles), body.OnRestart)
	}
	f := body.SecretFiles[0]
	if f.Name != "flow-trace-capability" || f.Mode != 0o400 || f.UID != 999 || f.GID != 999 || len(f.ContentB64) != 43 {
		t.Fatalf("secret file %s mode %o owner %d:%d with %d bytes", f.Name, f.Mode, f.UID, f.GID, len(f.ContentB64))
	}
	return string(f.ContentB64)
}

// traceConfigOf returns the attempt ID in the trace env variable of the nth VM
// ("" when the variable is not set).
func (n *recordingNexus) traceConfigOf(t *testing.T, i int) string {
	t.Helper()
	n.mu.Lock()
	defer n.mu.Unlock()
	body := n.vms[i]
	if !strings.Contains(body, traceEnvVar) {
		return ""
	}
	var found string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if k == traceEnvVar {
					found, _ = x.(string)
				}
				walk(x)
			}
		case []any:
			for _, x := range v {
				walk(x)
				if s, ok := x.(string); ok && strings.HasPrefix(s, traceEnvVar+"=") {
					found = strings.TrimPrefix(s, traceEnvVar+"=")
				}
			}
		}
	}
	var doc any
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("vm body: %v", err)
	}
	walk(doc)
	var cfg struct {
		Enabled   bool   `json:"enabled"`
		AttemptID string `json:"attempt_id"`
		MaxBytes  string `json:"max_bytes"`
	}
	if err := json.Unmarshal([]byte(found), &cfg); err != nil || !cfg.Enabled || cfg.AttemptID == "" {
		t.Fatalf("%s = %q (%v)", traceEnvVar, found, err)
	}
	return cfg.AttemptID
}

type traceEnv struct {
	env      *harness.Env
	worker   *harness.Client // authenticates as the instance's worker identity
	lead     *harness.Client // the bootstrap admin
	plain    *harness.Client // may read and write items, nothing else
	reader   *harness.Client
	nexus    *recordingNexus
	instance string
	item     string
}

// newTraceEnv has a work item that has not started yet. image is the worker
// image of the instance. policy turns capture on for the item with traceImage
// on the allowlist.
func newTraceEnv(t *testing.T, image string, policy bool) *traceEnv {
	t.Helper()
	nexus := &recordingNexus{workerNexus: &workerNexus{}}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL, "FLOW_BOOTSTRAP_ADMIN=kazw"),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--nexus-teardown-reconcile-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &traceEnv{env: env, nexus: nexus}
	e.worker = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev", "user"))
	// lead is the bootstrap admin: it sets everything up and moves the item.
	e.lead = harness.NewClient(env.Daemon.BaseURL(), env.JWKS.SignJWTWithGroups("id-kazw", "kazw", "kazw", nil))
	e.plain = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-plain", "plain", "Plain", "user"))
	// Reading traces is a separate permission.
	expect(t, e.lead, http.StatusOK, "POST", "/v1/policy/import", map[string]any{"flow": []any{
		map[string]any{"project": "*", "principals": []string{"dev", "plain", "reviewer"}, "capabilities": []string{"work_item:read", "work_item:write"}},
		map[string]any{"project": "*", "principals": []string{"trace-reader"}, "capabilities": []string{"worker_trace:read", "work_item:read"}},
	}}, nil)

	var inst, item struct {
		ID string `json:"id"`
	}
	runtime := map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"dev"},
		"kernel": "k1", "launch_policy": "lp1"}
	if image != "" {
		runtime["image"] = image
	}
	if st, body, err := e.lead.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "traces",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": runtime}},
	}, &inst); err != nil || st != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", st, body, err)
	}
	if st, body, err := e.lead.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{
		"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &item); err != nil || st != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", st, body, err)
	}
	e.instance, e.item = inst.ID, item.ID
	if policy {
		e.setPolicy(t, map[string]any{"enabled": true, "repo": "app", "work_item_id": item.ID,
			"images": []map[string]any{{"image": traceImage, "kernel": "k1", "launch_policy": "lp1"}}})
	}
	e.reader = harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-reader", "trace-reader", "Reader", "user"))
	return e
}

func (e *traceEnv) setPolicy(t *testing.T, body map[string]any) {
	t.Helper()
	if st, raw, err := e.lead.Do("PUT", "/v1/_e2e/trace-policy/"+e.instance, body, nil); err != nil || st != http.StatusNoContent {
		t.Fatalf("set policy: status=%d body=%s err=%v", st, raw, err)
	}
}

func (e *traceEnv) transition(t *testing.T, id string) {
	t.Helper()
	moveItem(t, e.lead, e.item, id)
}

// waitTornDown waits until Flow has torn the worker down. The fake Nexus sees the
// deletes before Flow closes the worker's trace; the audit event comes after.
func (e *traceEnv) waitTornDown(t *testing.T) {
	t.Helper()
	eventually(t, "teardown", func() bool {
		st, raw, err := e.lead.Do("GET", "/v1/audit/_diag/by-workflow/"+e.instance, nil, nil)
		return err == nil && st == http.StatusOK && strings.Contains(string(raw), `"worker_torn_down"`)
	})
}

// start moves the item into progress and waits for the nth VM.
func (e *traceEnv) start(t *testing.T, vms int) {
	t.Helper()
	e.transition(t, "trn_df_start")
	eventually(t, "spawn", func() bool { return e.nexus.startCount() >= vms })
}

// capability returns the capability that the newest worker got.
func (e *traceEnv) capability(t *testing.T) string {
	t.Helper()
	e.nexus.mu.Lock()
	last := len(e.nexus.vms) - 1
	e.nexus.mu.Unlock()
	return e.nexus.capabilityOf(t, last)
}

func (e *traceEnv) post(c *harness.Client, capability string, body any) (int, string) {
	headers := map[string]string{}
	if capability != "" {
		headers["X-Flow-Trace-Capability"] = capability
	}
	st, raw, _ := c.DoWithHeaders("POST", "/v1/items/"+e.item+"/traces", headers, body, nil)
	return st, string(raw)
}

type listed struct {
	Events        []map[string]any `json:"events"`
	NextPageToken string           `json:"next_page_token"`
	Complete      bool             `json:"complete"`
}

func (e *traceEnv) list(t *testing.T, query string) listed {
	t.Helper()
	var out listed
	expect(t, e.reader, http.StatusOK, "GET", "/v1/items/"+e.item+"/traces"+query, nil, &out)
	return out
}

func tev(attempt string, seq int, body map[string]any) map[string]any {
	ev := map[string]any{"version": 1, "attempt_id": attempt, "seq": seq}
	for k, v := range body {
		ev[k] = v
	}
	return ev
}

// failFixPass is a worker's attempt: a failing test, the fix, a passing test.
func failFixPass(attempt string, withEnd bool) []map[string]any {
	evs := []map[string]any{
		tev(attempt, 1, map[string]any{"start": map[string]any{"runner": "r", "task": "fix the sum"}}),
		tev(attempt, 2, map[string]any{"assistant_text": map[string]any{"text": "running the tests"}}),
		tev(attempt, 3, map[string]any{"tool_call": map[string]any{"call_id": "c1", "name": "bash", "arguments": map[string]any{"command": "go test"}}}),
		tev(attempt, 4, map[string]any{"tool_result": map[string]any{"call_id": "c1", "text": "FAIL TestSum", "error": true, "exit_code": 1}}),
		tev(attempt, 5, map[string]any{"tool_call": map[string]any{"call_id": "c2", "name": "bash", "arguments": map[string]any{"command": "sed -i s/a/b/ sum.go"}}}),
		tev(attempt, 6, map[string]any{"tool_result": map[string]any{"call_id": "c2", "exit_code": 0}}),
		tev(attempt, 7, map[string]any{"tool_call": map[string]any{"call_id": "c3", "name": "bash", "arguments": map[string]any{"command": "go test"}}}),
		tev(attempt, 8, map[string]any{"tool_result": map[string]any{"call_id": "c3", "text": "ok", "exit_code": 0}}),
		tev(attempt, 9, map[string]any{"final_answer": map[string]any{"text": "fixed"}}),
	}
	if withEnd {
		evs = append(evs, tev(attempt, 10, map[string]any{"end": map[string]any{"status": "WORKER_TRACE_END_STATUS_COMPLETE"}}))
	}
	return evs
}

func TestWorkerTrace_DisabledSetsNothingAndRefusesAppends(t *testing.T) {
	for name, c := range map[string]struct {
		image  string
		policy bool
	}{
		"no policy":                  {traceImage, false},
		"image not on the allowlist": {traceOther, true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTraceEnv(t, c.image, c.policy)
			e.start(t, 1)
			if got := e.nexus.traceConfigOf(t, 0); got != "" {
				t.Fatalf("the worker got a trace config: %s", got)
			}
			if strings.Contains(e.nexus.createBody(0), "secret_files") {
				t.Fatal("the VM create request has secret_files")
			}
			for _, capability := range []string{"", "made-up"} {
				if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": "x", "events": []any{}}); st != http.StatusForbidden {
					t.Fatalf("append: status=%d body=%s", st, body)
				}
			}
		})
	}
}

func TestWorkerTrace_RedactsAndReadsAfterTeardown(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt := e.nexus.traceConfigOf(t, 0)
	capability := e.capability(t)

	// A secret in every kind of event.
	evs := failFixPass(attempt, true)
	evs[0]["start"].(map[string]any)["task"] = "task " + secret
	evs[1]["assistant_text"].(map[string]any)["text"] = "text " + secret
	evs[2]["tool_call"].(map[string]any)["arguments"] = map[string]any{"command": "echo " + secret}
	evs[3]["tool_result"].(map[string]any)["text"] = "out " + secret
	evs[8]["final_answer"].(map[string]any)["text"] = "answer " + secret
	evs[9]["end"].(map[string]any)["reason"] = secret
	st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": evs})
	if st != http.StatusOK || !strings.Contains(body, `"accepted_through_seq":"10"`) {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	// An identical retry changes nothing; a different event at a stored seq is a typed 409.
	if st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": evs[:3]}); st != http.StatusOK {
		t.Fatalf("retry: status=%d body=%s", st, body)
	}
	changed := tev(attempt, 2, map[string]any{"assistant_text": map[string]any{"text": "something else"}})
	st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{changed}})
	if st != http.StatusConflict || !strings.Contains(body, "WORKER_TRACE_ERROR_CODE_CONFLICT") || !strings.Contains(body, `"accepted_through_seq":"10"`) {
		t.Fatalf("conflict: status=%d body=%s", st, body)
	}
	if strings.Contains(body, "something else") {
		t.Fatalf("a 4xx body holds event content: %s", body)
	}

	// The item goes to review: the worker is torn down and the attempt closes.
	e.transition(t, "trn_df_review")
	e.waitTornDown(t)
	if st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": evs[:1]}); st != http.StatusForbidden {
		t.Fatalf("append after teardown: status=%d body=%s", st, body)
	}

	// Fail, fix and pass are still readable, redacted, in pages.
	var all []map[string]any
	token, pages := "", 0
	for {
		page := e.list(t, "?page_size=4&page_token="+token)
		all = append(all, page.Events...)
		pages++
		if page.NextPageToken == "" {
			if !page.Complete {
				t.Fatal("the last page of a complete attempt is not complete")
			}
			break
		}
		if page.Complete {
			t.Fatal("a page that is not the last says complete")
		}
		token = page.NextPageToken
	}
	if len(all) != 10 || pages != 3 {
		t.Fatalf("events = %d in %d pages", len(all), pages)
	}
	raw, _ := json.Marshal(all)
	if strings.Contains(string(raw), secret) || strings.Count(string(raw), "REDACTED") < 6 {
		t.Fatalf("trace after redaction: %s", raw)
	}
	if !strings.Contains(string(raw), `"exit_code":1`) || !strings.Contains(string(raw), `"text":"ok"`) {
		t.Fatalf("fail and pass are missing: %s", raw)
	}

	// Nothing that Flow said holds the secret: not the audit log either.
	var audit struct {
		Events []json.RawMessage `json:"events"`
	}
	if st, raw, _ := e.lead.Do("GET", "/v1/audit/_diag/by-workflow/"+e.instance, nil, &audit); st != http.StatusOK || strings.Contains(string(raw), secret) {
		t.Fatalf("audit: status=%d body=%s", st, raw)
	} else if strings.Count(string(raw), "worker_trace_read") != 3 || strings.Contains(string(raw), attempt) {
		t.Fatalf("audit should hold the three reads and no attempt ID: %s", raw)
	}
}

func TestWorkerTrace_SecretNeverReachesFlowsLog(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt := e.nexus.traceConfigOf(t, 0)
	capability := e.capability(t)
	evs := failFixPass(attempt, false)[:4]
	evs[3]["tool_result"].(map[string]any)["text"] = secret
	e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": evs})
	// Rejected requests, too: a conflict, a malformed one and an oversized one.
	bad := tev(attempt, 2, map[string]any{"assistant_text": map[string]any{"text": secret}})
	e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{bad}})
	e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{tev(attempt, 5, map[string]any{"tool_result": map[string]any{"call_id": secret}})}})
	e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{tev(attempt, 5, map[string]any{"assistant_text": map[string]any{"text": secret + strings.Repeat("a", 70<<10)}})}})
	e.list(t, "")
	if log := e.env.Daemon.LogText(); strings.Contains(log, secret) || strings.Contains(log, capability) {
		t.Fatalf("the daemon log holds the secret or the capability")
	}
}

func TestWorkerTrace_ReadNeedsItsOwnPermission(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	for _, c := range []*harness.Client{e.worker, e.plain} {
		if st, body, _ := c.Do("GET", "/v1/items/"+e.item+"/traces", nil, nil); st != http.StatusForbidden {
			t.Fatalf("read without worker_trace:read: status=%d body=%s", st, body)
		}
	}
}

func TestWorkerTrace_CrashIsIncompleteAndRetryGetsANewAttempt(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	first := e.nexus.traceConfigOf(t, 0)
	oldCapability := e.capability(t)

	// The worker dies after the failing test: no end event.
	if st, body := e.post(e.worker, oldCapability, map[string]any{"attempt_id": first, "events": failFixPass(first, false)[:4]}); st != http.StatusOK {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	e.transition(t, "trn_df_review")
	e.waitTornDown(t)
	page := e.list(t, "?attempt_id="+first)
	if len(page.Events) != 4 || page.Complete {
		t.Fatalf("crashed attempt: %d events, complete=%v", len(page.Events), page.Complete)
	}

	// Rework starts a new worker with a new attempt; the old attempt, with its
	// capability, is refused.
	e.transition(t, "trn_df_gate")
	reviewer := harness.NewClient(e.env.Daemon.BaseURL(), e.env.Daemon.SignJWT("usr-rev", "reviewer", "Reviewer", "user"))
	if st, body, err := reviewer.PostJSON("/v1/items/"+e.item+"/reject", map[string]any{"comment": "again"}, nil); err != nil || st != http.StatusOK {
		t.Fatalf("reject: status=%d body=%s err=%v", st, body, err)
	}
	eventually(t, "respawn", func() bool { return e.nexus.startCount() >= 2 })
	second := e.nexus.traceConfigOf(t, 1)
	if second == "" || second == first {
		t.Fatalf("attempt ids: %q then %q", first, second)
	}
	if st, body := e.post(e.worker, oldCapability, map[string]any{"attempt_id": first, "events": failFixPass(first, false)[4:5]}); st != http.StatusForbidden {
		t.Fatalf("old attempt: status=%d body=%s", st, body)
	}
	if st, body := e.post(e.worker, oldCapability, map[string]any{"attempt_id": second, "events": failFixPass(second, false)[:1]}); st != http.StatusForbidden {
		t.Fatalf("old capability on the new attempt: status=%d body=%s", st, body)
	}
	newCapability := e.capability(t)
	if newCapability == oldCapability {
		t.Fatal("the capability was reused")
	}
	if st, body := e.post(e.worker, newCapability, map[string]any{"attempt_id": first, "events": failFixPass(first, false)[:1]}); st != http.StatusForbidden {
		t.Fatalf("new capability on the old attempt id: status=%d body=%s", st, body)
	}
	if st, body := e.post(e.worker, newCapability, map[string]any{"attempt_id": second, "events": failFixPass(second, false)[:1]}); st != http.StatusOK {
		t.Fatalf("new attempt: status=%d body=%s", st, body)
	}
}

func TestWorkerTrace_AnotherWorkerOfTheSameIdentityChangesNothing(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt := e.nexus.traceConfigOf(t, 0)
	capability := e.capability(t)
	if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, false)[:2]}); st != http.StatusOK {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	// The same identity and the known attempt_id, but no capability (or another one),
	// with bodies that would conflict, gap, overflow or mark the attempt incomplete.
	hostile := []map[string]any{
		{"attempt_id": attempt, "events": []any{tev(attempt, 2, map[string]any{"assistant_text": map[string]any{"text": "other"}})}},
		{"attempt_id": attempt, "events": []any{tev(attempt, 9, map[string]any{"assistant_text": map[string]any{"text": "x"}})}},
		{"attempt_id": attempt, "events": []any{tev(attempt, 3, map[string]any{"assistant_text": map[string]any{"text": strings.Repeat("a", 70<<10)}})}},
	}
	for _, body := range hostile {
		for _, c := range []string{"", "not-the-capability", attempt} {
			if st, raw := e.post(e.worker, c, body); st != http.StatusForbidden || strings.Contains(raw, "accepted_through_seq") {
				t.Fatalf("hostile append (%q): status=%d body=%s", c, st, raw)
			}
		}
	}
	// A reader that is not the worker cannot append even with the capability.
	if st, raw := e.post(e.plain, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, false)[2:3]}); st != http.StatusForbidden {
		t.Fatalf("non-worker with the capability: status=%d body=%s", st, raw)
	}
	// The real worker carries on, and the attempt is not incomplete.
	if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, true)[2:]}); st != http.StatusOK {
		t.Fatalf("append after the hostile ones: status=%d body=%s", st, body)
	}
	e.transition(t, "trn_df_review")
	e.waitTornDown(t)
	if page := e.list(t, "?page_size=500"); len(page.Events) != 10 || !page.Complete {
		t.Fatalf("trace: %d events, complete=%v", len(page.Events), page.Complete)
	}
}

func TestWorkerTrace_LimitsAndTypedErrors(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt := e.nexus.traceConfigOf(t, 0)
	capability := e.capability(t)
	if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, false)[:2]}); st != http.StatusOK {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	// A gap is a typed 409.
	st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{tev(attempt, 7, map[string]any{"assistant_text": map[string]any{"text": "x"}})}})
	if st != http.StatusConflict || !regexp.MustCompile(`WORKER_TRACE_ERROR_CODE_GAP`).MatchString(body) {
		t.Fatalf("gap: status=%d body=%s", st, body)
	}
	// Malformed events are a 400 that quotes nothing.
	st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{tev(attempt, 3, map[string]any{"tool_result": map[string]any{"call_id": "nope", "text": secret}})}})
	if st != http.StatusBadRequest || strings.Contains(body, secret) {
		t.Fatalf("result without a call: status=%d body=%s", st, body)
	}
	// An event over 64 KiB is a typed 413 with the last accepted seq.
	big := tev(attempt, 3, map[string]any{"assistant_text": map[string]any{"text": strings.Repeat("a", 70<<10)}})
	st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": []any{big}})
	if st != http.StatusRequestEntityTooLarge || !strings.Contains(body, `"accepted_through_seq":"2"`) {
		t.Fatalf("large event: status=%d body=%s", st, body)
	}
	// So is a body over the request limit, and 257 events.
	many := make([]any, 257)
	for i := range many {
		many[i] = tev(attempt, 3+i, map[string]any{"assistant_text": map[string]any{"text": "x"}})
	}
	if st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": many}); st != http.StatusRequestEntityTooLarge {
		t.Fatalf("257 events: status=%d body=%s", st, body)
	}
	// The attempt is incomplete for good, even if an end event follows.
	if st, body = e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, true)[2:]}); st != http.StatusOK {
		t.Fatalf("append after limits: status=%d body=%s", st, body)
	}
	if page := e.list(t, "?page_size=500"); len(page.Events) != 10 || page.Complete {
		t.Fatalf("trace: %d events, complete=%v", len(page.Events), page.Complete)
	}
}

// The capability goes to Nexus and nowhere else.
func TestWorkerTrace_CapabilityIsInNoOutput(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt, capability := e.nexus.traceConfigOf(t, 0), e.capability(t)
	if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, true)}); st != http.StatusOK {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	if body := e.nexus.createBody(0); strings.Contains(body, capability) {
		t.Fatal("the capability is in the VM create request outside secret_files")
	}
	check := func(when string) {
		t.Helper()
		for _, path := range []string{"/v1/items/" + e.item, "/v1/items/" + e.item + "/history", "/v1/items/" + e.item + "/worker",
			"/v1/instances/" + e.instance, "/v1/instances/" + e.instance + "/items", "/v1/audit/_diag/by-workflow/" + e.instance} {
			st, raw, err := e.lead.Do("GET", path, nil, nil)
			if err != nil || st != http.StatusOK || leaks(string(raw), capability) {
				t.Fatalf("%s: GET %s holds the capability or failed: status=%d %v", when, path, st, err)
			}
		}
		if _, raw, err := e.reader.Do("GET", "/v1/items/"+e.item+"/traces", nil, nil); err != nil || leaks(string(raw), capability) {
			t.Fatalf("%s: the trace holds the capability or failed: %v", when, err)
		}
		if leaks(e.env.Daemon.LogText(), capability) {
			t.Fatalf("%s: the log holds the capability", when)
		}
	}
	check("while it runs")
	e.transition(t, "trn_df_review")
	e.waitTornDown(t)
	check("after teardown")
}

// leaks reports whether text holds the capability, its base64 or its hash.
func leaks(text, capability string) bool {
	sum := sha256.Sum256([]byte(capability))
	return strings.Contains(text, capability) || strings.Contains(text, base64.StdEncoding.EncodeToString([]byte(capability))) ||
		strings.Contains(text, hex.EncodeToString(sum[:]))
}

// A Nexus without secret files still starts the worker, without a trace, and
// what it quotes from the request goes nowhere.
func TestWorkerTrace_NexusWithoutSecretFilesStartsTheWorkerUntraced(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.nexus.mu.Lock()
	e.nexus.refuseSecrets = true
	e.nexus.mu.Unlock()
	e.start(t, 1)
	capability := e.nexus.capabilityOf(t, 0) // of the refused create
	if strings.Contains(e.nexus.createBody(1), "secret_files") || e.nexus.traceConfigOf(t, 1) != "" {
		t.Fatal("the second create still has the trace")
	}
	if st, body := e.post(e.worker, capability, map[string]any{"attempt_id": "x", "events": []any{}}); st != http.StatusForbidden {
		t.Fatalf("append: status=%d body=%s", st, body)
	}
	var audit string
	eventually(t, "spawn audit", func() bool {
		_, raw, _ := e.lead.Do("GET", "/v1/audit/_diag/by-workflow/"+e.instance, nil, nil)
		audit = string(raw)
		return strings.Contains(audit, `"worker_spawned"`)
	})
	if log := e.env.Daemon.LogText(); leaks(audit, capability) || leaks(log, capability) || !strings.Contains(log, "trace capability") {
		t.Fatal("the audit or the log holds the capability, or the log does not say that there is no trace")
	}
}

// The test-only issuer replaces the capability: the one before stops at once.
func TestWorkerTrace_ReissueRevokesTheEarlierCapability(t *testing.T) {
	e := newTraceEnv(t, traceImage, true)
	e.start(t, 1)
	attempt, first := e.nexus.traceConfigOf(t, 0), e.capability(t)
	var out struct {
		Capability string `json:"capability"`
	}
	expect(t, e.lead, http.StatusOK, "POST", "/v1/_e2e/items/"+e.item+"/trace-capability", nil, &out)
	body := map[string]any{"attempt_id": attempt, "events": failFixPass(attempt, false)[:1]}
	if st, raw := e.post(e.worker, first, body); st != http.StatusForbidden {
		t.Fatalf("earlier capability: status=%d body=%s", st, raw)
	}
	if st, raw := e.post(e.worker, out.Capability, body); st != http.StatusOK {
		t.Fatalf("new capability: status=%d body=%s", st, raw)
	}
}
