// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

var spawnAttemptRe = regexp.MustCompile(`FLOW_SPAWN_ATTEMPT_ID\W+(spa_[0-9a-f]+)`)

// holdNexus is a fake Nexus that holds VMs; every other call goes to vmNexus.
type holdNexus struct {
	*vmNexus
	mu       sync.Mutex
	attempts []string // FLOW_SPAWN_ATTEMPT_ID of each VM create
	labels   []map[string]string
	holds    []map[string]any
	releases []map[string]any
	block    chan struct{} // when set, hold calls wait on it
	asked    chan struct{} // when set, gets a token when a hold call arrives
	creating chan struct{} // when set, VM creates wait on it before they answer
	starting chan struct{} // when set, VM starts wait on it before they answer; the VM runs already
}

func (n *holdNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.URL.Path == "/v1/vms" {
		body, _ := io.ReadAll(r.Body)
		var vm struct {
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal(body, &vm); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		if m := spawnAttemptRe.FindSubmatch(body); m != nil {
			n.mu.Lock()
			n.labels = append(n.labels, vm.Labels)
			n.attempts = append(n.attempts, string(m[1]))
			n.mu.Unlock()
		}
		if bytes.Contains(body, []byte("NEXUS_VM_ID")) {
			http.Error(w, "NEXUS_VM_ID is reserved", http.StatusUnprocessableEntity)
			return
		}
		if n.creating != nil {
			<-n.creating
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		n.vmNexus.ServeHTTP(w, r)
		return
	}
	if !strings.HasSuffix(r.URL.Path, "/hold") {
		n.vmNexus.ServeHTTP(w, r)
		if n.starting != nil && strings.HasSuffix(r.URL.Path, "/start") {
			select {
			case <-n.starting:
			case <-r.Context().Done():
			}
		}
		return
	}
	if n.asked != nil {
		n.asked <- struct{}{}
	}
	if n.block != nil {
		<-n.block
	}
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	n.mu.Lock()
	defer n.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		n.holds = append(n.holds, req)
		_, _ = fmt.Fprintf(w, `{"held":true,"generation":%d,"hold_id":%q}`, len(n.holds), req["hold_id"])
		return
	}
	n.releases = append(n.releases, req)
	_, _ = io.WriteString(w, `{"held":false}`)
}

func (n *holdNexus) snapshot() (attempts []string, holds, releases []map[string]any) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.attempts...), append([]map[string]any(nil), n.holds...), append([]map[string]any(nil), n.releases...)
}

// workerVM waits until the first worker VM runs and returns its ID. Neither an
// attempt nor a created VM is enough: no worker can call Flow before that.
func (n *holdNexus) workerVM(t *testing.T) (id string) {
	t.Helper()
	eventually(t, "the worker VM", func() bool {
		n.with(func() {
			for name, state := range n.vms {
				if state == "running" {
					id = name
				}
			}
		})
		return id != ""
	})
	return id
}

type holdView struct {
	holdBody
	Runner struct {
		Status string `json:"status"`
	} `json:"runner"`
	VM struct {
		Status           string `json:"status"`
		VMHoldGeneration uint32 `json:"vm_hold_generation"`
	} `json:"vm"`
}

// TestHolds_DeliverToWorker follows a worker hold: the runner's long-poll
// answers at once, Nexus holds the VM without waiting for the runner, acks
// from a stale generation or another attempt are refused with 409, and the
// runner's wait on the hold answers when it is released, which releases the
// VM without a thaw.
func TestHolds_DeliverToWorker(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}, block: make(chan struct{})}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0"))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), person)
	runner := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "flow-dev", "preferred_username": "flow-dev", "type": "agent"})
	stranger := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "other-dev", "preferred_username": "other-dev", "type": "agent"})

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"flow-dev"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Hold me"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	vmID := nexus.workerVM(t)
	attempts, _, _ := nexus.snapshot()
	nexus.mu.Lock()
	labels := nexus.labels[0]
	nexus.mu.Unlock()
	if want := map[string]string{"flow.item": item.ID, "flow.instance": inst.ID}; !maps.Equal(labels, want) {
		t.Errorf("worker VM labels = %v, want %v", labels, want)
	}
	target := "worker:wkr_" + item.ID
	attempt := map[string]any{"worker": map[string]any{"spawn_attempt_id": attempts[0], "vm_id": vmID}}

	// The runner long-polls before the hold exists.
	expectStatus(t, env, "wait too long", runner, "GET", "/v1/holds?target="+target+"&active=true&wait=31s", nil, http.StatusBadRequest)
	polled := make(chan []byte, 1)
	go func() {
		polled <- expectStatus(t, env, "runner polls", runner, "GET", "/v1/holds?target="+target+"&active=true&wait=20s", nil, http.StatusOK)
	}()
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "look"}, http.StatusCreated))
	var active struct {
		Active bool     `json:"active"`
		Hold   holdBody `json:"hold"`
	}
	select {
	case raw := <-polled:
		if err := json.Unmarshal(raw, &active); err != nil || !active.Active || active.Hold.HoldID != h.HoldID {
			t.Fatalf("long-poll = %s (%v)", raw, err)
		}
		if time.Since(start) > 5*time.Second {
			t.Fatalf("long-poll answered after %s", time.Since(start))
		}
	case <-time.After(25 * time.Second):
		t.Fatal("the long-poll never answered")
	}

	// Nexus is still answering, and the runner acks meanwhile: neither waits
	// for the other.
	ack := func(who, token string, gen uint32, att map[string]any, status string, want int) []byte {
		return expectStatus(t, env, who, token, "POST", "/v1/holds/"+h.HoldID+"/runner-status",
			map[string]any{"hold_id": h.HoldID, "generation": gen, "attempt": att, "status": status}, want)
	}
	var got holdView
	_ = json.Unmarshal(ack("runner latches", runner, h.Generation, attempt, "holding", http.StatusOK), &got)
	if got.State != "holding" || got.Runner.Status != "holding" {
		t.Fatalf("after holding = %+v", got)
	}
	close(nexus.block)
	eventually(t, "the Nexus hold", func() bool { _, holds, _ := nexus.snapshot(); return len(holds) == 1 })
	if _, holds, _ := nexus.snapshot(); holds[0]["hold_id"] != h.HoldID {
		t.Fatalf("nexus hold = %v", holds[0])
	}

	var conflict struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(ack("stale generation", runner, h.Generation+1, attempt, "quiesced", http.StatusConflict), &conflict)
	if conflict.Code != "stale_generation" {
		t.Errorf("stale generation code = %q", conflict.Code)
	}
	old := map[string]any{"worker": map[string]any{"spawn_attempt_id": "spa_old", "vm_id": vmID}}
	_ = json.Unmarshal(ack("old attempt", runner, h.Generation, old, "quiesced", http.StatusConflict), &conflict)
	if conflict.Code != "attempt_mismatch" {
		t.Errorf("old attempt code = %q", conflict.Code)
	}
	ack("stranger acks", stranger, h.Generation, attempt, "quiesced", http.StatusForbidden)
	ack("runner releases", runner, h.Generation, attempt, "released", http.StatusBadRequest)
	_ = json.Unmarshal(ack("runner confirms", runner, h.Generation, attempt, "quiesced", http.StatusOK), &got)
	if got.State != "quiesced" {
		t.Fatalf("after quiesced = %+v", got)
	}
	eventually(t, "the VM delivery", func() bool {
		var v holdView
		_ = json.Unmarshal(expectStatus(t, env, "read", person, "GET", "/v1/holds/"+h.HoldID, nil, http.StatusOK), &v)
		return v.VM.Status == "held" && v.VM.VMHoldGeneration == 1
	})

	// The runner waits for the release.
	released := make(chan []byte, 1)
	go func() {
		released <- expectStatus(t, env, "runner waits", runner, "GET", "/v1/holds/"+h.HoldID+"?wait=20s", nil, http.StatusOK)
	}()
	time.Sleep(200 * time.Millisecond)
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	select {
	case raw := <-released:
		if r := decodeHold(t, raw); r.State != "released" || r.Generation != h.Generation {
			t.Fatalf("wait answered %s", raw)
		}
	case <-time.After(25 * time.Second):
		t.Fatal("the hold wait never answered")
	}
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })
	if _, _, rel := nexus.snapshot(); rel[0]["resume"] == true || rel[0]["generation"] != float64(1) {
		t.Errorf("nexus release = %v", rel[0])
	}
}

// TestHolds_PlacedBeforeVMExists: a hold placed while Nexus still creates the
// worker's VM is delivered once the VM exists, and its release releases it.
func TestHolds_PlacedBeforeVMExists(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}, creating: make(chan struct{})}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	create := sync.OnceFunc(func() { close(nexus.creating) })
	t.Cleanup(create) // or srv.Close would wait forever
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--hold-confirm-window", "1h"))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), person)

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"flow-dev"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Hold me early"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	eventually(t, "the VM create", func() bool { a, _, _ := nexus.snapshot(); return len(a) == 1 })
	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "early"}, http.StatusCreated))
	if _, holds, _ := nexus.snapshot(); len(holds) != 0 {
		t.Fatalf("nexus holds before the VM exists = %v", holds)
	}

	create()
	eventually(t, "the VM delivery", func() bool {
		var v holdView
		_ = json.Unmarshal(expectStatus(t, env, "read", person, "GET", "/v1/holds/"+h.HoldID, nil, http.StatusOK), &v)
		return v.VM.Status == "held" && v.VM.VMHoldGeneration == 1
	})
	if _, holds, _ := nexus.snapshot(); len(holds) != 1 || holds[0]["hold_id"] != h.HoldID {
		t.Fatalf("nexus holds = %v, want %s once", holds, h.HoldID)
	}
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })
}

// TestHolds_ReleasedWhileNexusAnswers: a hold released while Nexus still
// answers its hold request is released in Nexus once the answer arrives.
func TestHolds_ReleasedWhileNexusAnswers(t *testing.T) {
	nexus := &holdNexus{vmNexus: &vmNexus{vms: map[string]string{}}, block: make(chan struct{}), asked: make(chan struct{}, 10)}
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	answer := sync.OnceFunc(func() { close(nexus.block) })
	t.Cleanup(answer) // or srv.Close would wait forever
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--worker-spawn-grace", "0s", "--github-events-interval", "0", "--hold-confirm-window", "1h"))
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	c := harness.NewClient(env.Daemon.BaseURL(), person)

	var inst, item struct {
		ID string `json:"id"`
	}
	if status, body, err := c.PostJSON("/v1/instances", map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "key": "app", "name": "App",
		"integration_configs": []map[string]any{
			{"adapter_type": "runtime", "config": map[string]any{"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": []string{"flow-dev"}}},
		},
	}, &inst); err != nil || status != http.StatusCreated {
		t.Fatalf("create instance: status=%d body=%s err=%v", status, body, err)
	}
	if status, body, err := c.PostJSON("/v1/instances/"+inst.ID+"/items", map[string]any{"title": "Hold me briefly"}, &item); err != nil || status != http.StatusCreated {
		t.Fatalf("create item: status=%d body=%s err=%v", status, body, err)
	}
	moveItem(t, c, item.ID, "trn_df_start")
	nexus.workerVM(t)
	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "worker", "target_id": "wkr_" + item.ID, "reason": "brief"}, http.StatusCreated))
	select {
	case <-nexus.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("Nexus was never asked to hold the VM")
	}
	expectStatus(t, env, "release", person, "POST", "/v1/holds/"+h.HoldID+"/release", map[string]any{"generation": h.Generation}, http.StatusOK)
	if _, holds, rel := nexus.snapshot(); len(holds) != 0 || len(rel) != 0 {
		t.Fatalf("before the answer: nexus holds = %v, releases = %v", holds, rel)
	}

	answer()
	eventually(t, "the Nexus release", func() bool { _, _, rel := nexus.snapshot(); return len(rel) == 1 })
	_, holds, rel := nexus.snapshot()
	if len(holds) != 1 || holds[0]["hold_id"] != h.HoldID || rel[0]["resume"] == true || rel[0]["generation"] != float64(1) {
		t.Fatalf("nexus holds = %v, releases = %v", holds, rel)
	}
}

// TestHolds_PersistentRunner covers a persistent agent's runner: its
// incarnation header is its attempt, and acks from another incarnation are
// refused.
func TestHolds_PersistentRunner(t *testing.T) {
	env := harness.NewEnv(t)
	t.Cleanup(func() { env.Cleanup(t) })
	person := env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")
	runner := env.JWKS.SignClaims(map[string]any{"aud": "flow", "sub": "agt-sentinel", "preferred_username": "agt-sentinel", "type": "agent"})
	poll := func(incarnation string) {
		req, _ := http.NewRequest(http.MethodGet, env.Daemon.BaseURL()+"/v1/holds?target=agent:agt-sentinel&active=true", nil)
		req.Header.Set("Authorization", "Bearer "+runner)
		req.Header.Set("X-Flow-Runner-Attempt", incarnation)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("poll as %s: %d", incarnation, resp.StatusCode)
		}
	}
	poll("inc-1")
	h := decodeHold(t, expectStatus(t, env, "hold", person, "POST", "/v1/holds",
		map[string]any{"target_kind": "agent", "target_id": "agt-sentinel"}, http.StatusCreated))
	ack := func(inc string, want int) {
		expectStatus(t, env, "ack "+inc, runner, "POST", "/v1/holds/"+h.HoldID+"/runner-status",
			map[string]any{"hold_id": h.HoldID, "generation": h.Generation, "attempt": map[string]any{"agent": map[string]any{"incarnation_id": inc}}, "status": "holding"}, want)
	}
	ack("inc-1", http.StatusOK)
	poll("inc-2") // the runner restarted
	ack("inc-1", http.StatusConflict)
	ack("inc-2", http.StatusOK)
}
