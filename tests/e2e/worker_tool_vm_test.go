// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/tests/e2e/harness"
)

var toolItemRe = regexp.MustCompile(`FLOW_WORK_ITEM_ID\W+(wi_[0-9a-f]+)`)

// toolNexus is a statefulNexus with keyed creates and exec tokens, as
// workfort.nexus.v1 describes them.
type toolNexus struct {
	*statefulNexus
	mu       sync.Mutex
	attempts map[string][]string // work item -> spawn attempts of its workers
	vms      map[string]*toolVM  // by ID
	drives   map[string]string   // scratch drives: name -> idempotency key
	keys     map[string]string   // idempotency key -> VM ID, also of a deleted one
	tokens   map[string]string   // live token -> VM ID
	minted   int
	log      []string         // "revoke <ID>", "delete <ID>"
	creates  []map[string]any // bodies of POST /v1/keyed/vms
	driveReq []map[string]any
	attached []string // "<drive> <VM ID> ro|rw"
	// loseAnswer drops the answer of the next VM create after it was made.
	loseAnswer bool
}

type toolVM struct {
	id, name, state string
	labels          any
}

func newToolNexus() *toolNexus {
	return &toolNexus{statefulNexus: newStatefulNexus(""), attempts: map[string][]string{}, vms: map[string]*toolVM{},
		drives: map[string]string{}, keys: map[string]string{}, tokens: map[string]string{}}
}

func (n *toolNexus) find(ref string) *toolVM {
	for _, v := range n.vms {
		if v.id == ref || v.name == ref {
			return v
		}
	}
	return nil
}

func (n *toolNexus) mint(id string) map[string]any {
	n.minted++
	token := fmt.Sprintf("nxe_secret-%d", n.minted)
	n.tokens[token] = id
	return map[string]any{"id": fmt.Sprintf("token-%d", n.minted), "vm_id": id, "token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
}

func (n *toolNexus) revoke(id string) {
	for token, vm := range n.tokens {
		if vm == id {
			delete(n.tokens, token)
		}
	}
}

func (n *toolNexus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(body)))
	var b map[string]any
	_ = json.Unmarshal(body, &b)
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
		if a, item := spawnAttemptRe.FindSubmatch(body), toolItemRe.FindSubmatch(body); a != nil && item != nil {
			n.attempts[string(item[1])] = append(n.attempts[string(item[1])], string(a[1]))
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/keyed/drives":
		name, key := b["name"].(string), b["idempotency_key"].(string)
		if have, ok := n.drives[name]; ok && have != key {
			http.Error(w, "name is taken", http.StatusConflict)
			return
		}
		n.drives[name] = key
		n.driveReq = append(n.driveReq, b)
		reply(http.StatusCreated, map[string]any{"drive": map[string]any{"id": "id-" + name, "name": name}, "revision": "1"})
		return
	case r.Method == http.MethodPost && r.URL.Path == "/v1/keyed/vms":
		n.creates = append(n.creates, b)
		name, key := b["name"].(string), b["idempotency_key"].(string)
		if id, ok := n.keys[key]; ok { // a replay, without a token
			reply(http.StatusCreated, map[string]any{"vm": map[string]any{"id": id, "name": name, "state": "stopped"}, "revision": "1"})
			return
		}
		v := &toolVM{id: fmt.Sprintf("tvm-%d", len(n.keys)+1), name: name, state: "stopped", labels: b["labels"]}
		n.vms[v.id], n.keys[key] = v, v.id
		grant := n.mint(v.id)
		if n.loseAnswer {
			n.loseAnswer = false
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		reply(http.StatusCreated, map[string]any{"vm": map[string]any{"id": v.id, "name": name, "state": v.state, "labels": v.labels}, "revision": "1", "exec_token": grant})
		return
	case len(parts) >= 3 && parts[1] == "vms" && strings.HasPrefix(parts[2], "t"): // tool-..., tvm-...
		v := n.find(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		switch action := strings.Join(append([]string{r.Method}, parts[3:]...), " "); action {
		case "GET":
			reply(http.StatusOK, map[string]any{"id": v.id, "name": v.name, "state": v.state, "labels": v.labels})
		case "DELETE":
			n.log = append(n.log, "delete "+v.id)
			n.revoke(v.id)
			delete(n.vms, v.id)
			reply(http.StatusNoContent, nil)
		case "POST start":
			v.state = "running"
			reply(http.StatusNoContent, nil)
		case "POST stop":
			v.state = "stopped"
			reply(http.StatusNoContent, nil)
		case "POST exec-tokens":
			reply(http.StatusCreated, n.mint(v.id))
		case "DELETE exec-tokens":
			n.log = append(n.log, "revoke "+v.id)
			n.revoke(v.id)
			reply(http.StatusNoContent, nil)
		case "POST exec":
			switch n.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] {
			case "":
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			case v.id:
				reply(http.StatusOK, map[string]any{"exit_code": 0})
			default:
				http.Error(w, "forbidden", http.StatusForbidden)
			}
		default:
			http.Error(w, "unexpected "+action, http.StatusTeapot)
		}
		return
	case len(parts) == 4 && parts[1] == "drives" && parts[3] == "attach" && strings.HasPrefix(fmt.Sprint(b["vm_id"]), "tvm-"):
		mode := map[bool]string{true: "ro", false: "rw"}[b["read_only"] == true]
		n.attached = append(n.attached, parts[2]+" "+b["vm_id"].(string)+" "+mode)
		reply(http.StatusOK, map[string]any{})
		return
	case len(parts) == 3 && parts[1] == "drives" && strings.HasPrefix(parts[2], "tls-") && r.Method == http.MethodDelete:
		if _, ok := n.drives[parts[2]]; !ok {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		delete(n.drives, parts[2])
		reply(http.StatusNoContent, nil)
		return
	}
	n.statefulNexus.ServeHTTP(w, r)
}

func (n *toolNexus) read(f func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	f()
}

type toolVMAnswer struct {
	VMID      string    `json:"vm_id"`
	VMName    string    `json:"vm_name"`
	Node      string    `json:"node"`
	Token     string    `json:"exec_token"`
	ExpiresAt time.Time `json:"exec_token_expires_at"`
}

type toolEnv struct {
	nexus       *toolNexus
	url         string
	dev, worker *harness.Client
	embedded    func(item string) *harness.Client
	inst        string
}

func newToolEnv(t *testing.T) *toolEnv {
	t.Helper()
	nexus := newToolNexus()
	srv := httptest.NewServer(nexus)
	t.Cleanup(srv.Close)
	repo := harness.NewGitRepo(t, "app")
	repo.Branch(t, "feat/w", true)
	combine := httptest.NewServer(repo.Handler(t))
	t.Cleanup(combine.Close)
	env := harness.NewEnv(t,
		harness.WithEnvDaemonEnv("FLOW_E2E_WORKER_NEXUS_URL="+srv.URL),
		harness.WithEnvExtraArgs("--combine-url", combine.URL, "--nexus-teardown-reconcile-interval", "100ms"))
	t.Cleanup(func() { env.Cleanup(t) })
	e := &toolEnv{nexus: nexus, url: srv.URL,
		dev:    harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-dev", "dev", "Dev User", "user")),
		worker: harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-app-dev", "app-dev", "App Dev", "agent")),
		embedded: func(item string) *harness.Client {
			name := "local-worker-" + strings.ReplaceAll(item, "_", "-")
			return harness.NewClient(env.Daemon.BaseURL(), env.Daemon.SignJWT("usr-"+name, name, name, "agent"))
		}}
	var inst struct {
		ID string `json:"id"`
	}
	expect(t, e.dev, http.StatusCreated, "POST", "/v1/instances", toolInstance(map[string]any{
		"image": "registry.example.com/tool:1", "dependency_drive": "deps", "cores": 2, "memory_mib": 2048, "root_size": "10G",
		"network_id": "strict", "max_duration_sec": 3600, "stopped_ttl_sec": 600, "user": "1000:1000",
	}), &inst)
	e.inst = inst.ID
	return e
}

func toolInstance(toolVM map[string]any) map[string]any {
	return map[string]any{
		"template_id": "tpl_builtin_dual_forge_sdlc", "team_id": "team-eng", "name": "workers",
		"integration_configs": []map[string]any{{"adapter_type": "runtime", "config": map[string]any{
			"keep_resources_in_scope": false, "master_drive": "m", "secrets_drive": "s", "worker_identity": "app-dev", "tool_vm": toolVM,
		}}},
	}
}

// start returns a new item with a running worker, and the worker's attempt.
func (e *toolEnv) start(t *testing.T) (item, attempt string) {
	t.Helper()
	var it struct {
		ID string `json:"id"`
	}
	expect(t, e.dev, http.StatusCreated, "POST", "/v1/instances/"+e.inst+"/items", map[string]any{
		"title": "w", "fields": map[string]any{"combine_repo": "app", "combine_branch": "feat/w", "base_branch": "master"},
	}, &it)
	moveItem(t, e.dev, it.ID, "trn_df_start")
	return it.ID, e.attempt(t, it.ID, 1)
}

// attempt waits until the item's nth worker runs and returns its attempt.
func (e *toolEnv) attempt(t *testing.T, item string, nth int) (attempt string) {
	t.Helper()
	eventually(t, fmt.Sprintf("worker %d of %s", nth, item), func() bool {
		var w workerInfo
		expect(t, e.dev, http.StatusOK, "GET", "/v1/items/"+item+"/worker", nil, &w)
		e.nexus.read(func() {
			if a := e.nexus.attempts[item]; len(a) == nth && w.State == "running" && len(w.Runs) == nth {
				attempt = a[nth-1]
			}
		})
		return attempt != ""
	})
	return attempt
}

func (e *toolEnv) call(t *testing.T, c *harness.Client, status int, item, attempt string) toolVMAnswer {
	t.Helper()
	var a toolVMAnswer
	expect(t, c, status, "POST", "/v1/items/"+item+"/worker/tool-vm", map[string]any{"spawn_attempt_id": attempt}, &a)
	return a
}

// exec returns the status of an exec call to Nexus itself.
func (e *toolEnv) exec(t *testing.T, vmID, token string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.url+"/v1/vms/"+vmID+"/exec", strings.NewReader(`{"cmd":["true"]}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// audited returns how many audit events of the type the instance has.
func (e *toolEnv) audited(t *testing.T, typ string) int {
	t.Helper()
	var got struct {
		Events []struct {
			Type string `json:"type"`
		} `json:"events"`
	}
	expect(t, e.dev, http.StatusOK, "GET", "/v1/audit?workflow_id="+e.inst+"&event_type="+typ, nil, &got)
	return len(got.Events)
}

// TestToolVM_OnePerAttemptWithoutSecrets: the item's worker gets one tool VM, which
// gets nothing of the runner, and a repeat replaces the token. Nobody else gets it.
func TestToolVM_OnePerAttemptWithoutSecrets(t *testing.T) {
	e := newToolEnv(t)
	item, attempt := e.start(t)
	e.call(t, e.dev, http.StatusForbidden, item, attempt) // not the worker's key
	e.call(t, e.worker, http.StatusForbidden, item, "")
	e.call(t, e.worker, http.StatusForbidden, item, "spa_0123")
	e.nexus.read(func() {
		if len(e.nexus.creates) != 0 {
			t.Fatalf("refused calls created %v", e.nexus.creates)
		}
	})

	first := e.call(t, e.worker, http.StatusCreated, item, attempt)
	if first.VMID == "" || first.Node != e.url || !first.ExpiresAt.After(time.Now()) || e.exec(t, first.VMID, first.Token) != http.StatusOK {
		t.Fatalf("answer = %s on %s until %s, want a usable VM", first.VMID, first.Node, first.ExpiresAt)
	}
	again := e.call(t, e.worker, http.StatusCreated, item, attempt)
	if again.VMID != first.VMID || again.Token == first.Token {
		t.Errorf("repeat: VM %s and same token = %v, want VM %s and a new token", again.VMID, again.Token == first.Token, first.VMID)
	}
	if old, now := e.exec(t, first.VMID, first.Token), e.exec(t, first.VMID, again.Token); old != http.StatusUnauthorized || now != http.StatusOK {
		t.Errorf("exec with the old token = %d, with the new one = %d", old, now)
	}

	e.nexus.read(func() {
		if len(e.nexus.creates) != 1 || len(e.nexus.driveReq) != 1 {
			t.Fatalf("%d VM and %d drive creates, want one each", len(e.nexus.creates), len(e.nexus.driveReq))
		}
		allowed := []string{"name", "image", "user", "network_id", "root_size", "cores", "memory_mib", "max_duration_sec", "stopped_ttl_sec", "labels", "idempotency_key", "exec_token"}
		for field := range e.nexus.creates[0] { // so no shares, secret_files or env
			if !slices.Contains(allowed, field) {
				t.Errorf("the tool VM is created with %s", field)
			}
		}
		if raw, _ := json.Marshal(e.nexus.creates[0]); strings.Contains(string(raw), attempt) {
			t.Error("the create tells the attempt's ID")
		}
		labels, _ := e.nexus.creates[0]["labels"].(map[string]any)
		if labels["flow.item"] != item || labels["flow.instance"] != e.inst || e.nexus.creates[0]["user"] != "1000:1000" {
			t.Errorf("create = %v", e.nexus.creates[0])
		}
		scratch := "tls-" + strings.ReplaceAll(item, "_", "-")
		if want := []string{scratch + " " + first.VMID + " rw", "id-deps " + first.VMID + " ro"}; !slices.Equal(e.nexus.attached, want) {
			t.Errorf("drives = %q, want %q", e.nexus.attached, want)
		}
	})

	var w struct {
		ToolVM struct {
			VMID  string `json:"vm_id"`
			State string `json:"state"`
		} `json:"tool_vm"`
	}
	expect(t, e.dev, http.StatusOK, "GET", "/v1/items/"+item+"/worker", nil, &w)
	if w.ToolVM.VMID != first.VMID || w.ToolVM.State != "running" {
		t.Errorf("inspect shows %+v", w.ToolVM)
	}
	_, inspect, _ := e.dev.Do("GET", "/v1/items/"+item+"/worker", nil, nil)
	if n := e.audited(t, "worker_tool_vm_created"); n != 1 {
		t.Errorf("%d worker_tool_vm_created events, want 1", n)
	}
	if strings.Contains(string(inspect), "nxe_") {
		t.Error("the exec token is in the worker's state")
	}
}

// TestWorkerToolVmRetry: the VM is idempotent, its token is not. A worker that never
// saw the first answer gets the same VM and a new token, and the unseen one ends.
// Refused callers change nothing about that. Connected workers share the project's
// identity, embedded ones have their item's.
func TestWorkerToolVmRetry(t *testing.T) {
	e := newToolEnv(t)
	for _, embedded := range []bool{false, true} {
		t.Run(fmt.Sprintf("embedded=%v", embedded), func(t *testing.T) {
			item, stale := e.start(t)
			other, _ := e.start(t)
			worker := e.worker
			if embedded {
				worker = e.embedded(item)
			}
			expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+item+"/worker/restart", nil, nil)
			attempt := e.attempt(t, item, 2)

			var lost string
			e.nexus.read(func() { e.nexus.loseAnswer = true; lost = fmt.Sprintf("nxe_secret-%d", e.nexus.minted+1) })
			if status, _, err := worker.Do("POST", "/v1/items/"+item+"/worker/tool-vm", map[string]any{"spawn_attempt_id": attempt}, nil); err != nil || status < 500 {
				t.Fatalf("status = %d, %v; want a server error", status, err)
			}
			var made string
			e.nexus.read(func() { made = e.nexus.tokens[lost] })
			a := e.call(t, worker, http.StatusCreated, item, attempt)
			if made == "" || a.VMID != made || e.exec(t, a.VMID, a.Token) != http.StatusOK || e.exec(t, a.VMID, lost) != http.StatusUnauthorized {
				t.Errorf("retry gave VM %s, want %s with only the new token working", a.VMID, made)
			}

			e.call(t, worker, http.StatusForbidden, item, stale)
			e.call(t, worker, http.StatusForbidden, item, "")
			// Another worker's key, although it names the current attempt.
			e.call(t, e.embedded(other), http.StatusForbidden, item, attempt)
			e.call(t, e.dev, http.StatusForbidden, item, attempt)
			if e.exec(t, a.VMID, a.Token) != http.StatusOK {
				t.Error("a refused call disturbed the current worker's token")
			}
		})
	}
}

// TestToolVM_CrossAttemptDenied: workers share an identity, and still none can get
// at the tool VM of another item or attempt.
func TestToolVM_CrossAttemptDenied(t *testing.T) {
	e := newToolEnv(t)
	itemA, attemptA := e.start(t)
	itemB, attemptB := e.start(t)
	a, b := e.call(t, e.worker, http.StatusCreated, itemA, attemptA), e.call(t, e.worker, http.StatusCreated, itemB, attemptB)
	e.call(t, e.worker, http.StatusForbidden, itemB, attemptA)
	e.call(t, e.worker, http.StatusForbidden, itemA, attemptB)
	if a.VMID == b.VMID || e.exec(t, b.VMID, a.Token) != http.StatusForbidden || e.exec(t, a.VMID, b.Token) != http.StatusForbidden {
		t.Error("a token works in the tool VM of another attempt")
	}
	if e.exec(t, b.VMID, b.Token) != http.StatusOK {
		t.Error("a refused call ended the other attempt's token")
	}

	// The item's next attempt gets another VM, and the old attempt nothing.
	expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+itemA+"/worker/restart", nil, nil)
	next := e.attempt(t, itemA, 2)
	c := e.call(t, e.worker, http.StatusCreated, itemA, next)
	e.call(t, e.worker, http.StatusForbidden, itemA, attemptA)
	if c.VMID == a.VMID || e.exec(t, c.VMID, a.Token) != http.StatusUnauthorized || e.exec(t, c.VMID, c.Token) != http.StatusOK {
		t.Errorf("after the restart: VM %s (before: %s)", c.VMID, a.VMID)
	}
}

// TestToolVM_RemovedWithWorker: whatever ends or holds the worker revokes the token,
// then removes the VM and its drive, and the attempt gets no other.
func TestToolVM_RemovedWithWorker(t *testing.T) {
	for name, tc := range map[string]struct {
		end    func(*testing.T, *toolEnv, string)
		status int // of a later call of the attempt
	}{
		"stop": {func(t *testing.T, e *toolEnv, item string) {
			expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+item+"/worker/stop", nil, nil)
		}, http.StatusForbidden},
		"restart": {func(t *testing.T, e *toolEnv, item string) {
			expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+item+"/worker/restart", nil, nil)
		}, http.StatusForbidden},
		"leave the step": {func(t *testing.T, e *toolEnv, item string) { moveItem(t, e.dev, item, "trn_df_review") }, http.StatusForbidden},
		"hold": {func(t *testing.T, e *toolEnv, item string) {
			expect(t, e.dev, http.StatusCreated, "POST", "/v1/holds", map[string]any{"target_kind": "worker", "target_id": "wkr_" + item, "reason": "e2e"}, nil)
		}, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			e := newToolEnv(t)
			item, attempt := e.start(t)
			a := e.call(t, e.worker, http.StatusCreated, item, attempt)
			tc.end(t, e, item)
			eventually(t, "the removal of the tool VM", func() (gone bool) {
				e.nexus.read(func() { gone = len(e.nexus.vms) == 0 && len(e.nexus.drives) == 0 })
				return gone
			})
			e.nexus.read(func() {
				if want := []string{"revoke " + a.VMID, "delete " + a.VMID}; !slices.Equal(e.nexus.log, want) {
					t.Errorf("Nexus saw %q, want %q", e.nexus.log, want)
				}
			})
			eventually(t, "the audit event", func() bool { return e.audited(t, "worker_tool_vm_removed") == 1 })
			e.call(t, e.worker, tc.status, item, attempt)
			e.nexus.read(func() {
				if len(e.nexus.vms) != 0 {
					t.Error("the ended attempt got another tool VM")
				}
			})
		})
	}
}

func TestToolVM_ConfigRefusedOnSave(t *testing.T) {
	e := newToolEnv(t)
	for field, value := range map[string]any{"shares": []string{"auth"}, "secret_files": []any{}, "user": "0:0", "env": map[string]string{"A": "b"}} {
		cfg := map[string]any{"image": "registry.example.com/tool:1", field: value}
		status, body, err := e.dev.Do("POST", "/v1/instances", toolInstance(cfg), nil)
		if err != nil || status != http.StatusUnprocessableEntity || !strings.Contains(string(body), "tool_vm") {
			t.Errorf("%s: status=%d body=%s err=%v", field, status, body, err)
		}
	}
}
