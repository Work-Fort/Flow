// SPDX-License-Identifier: Apache-2.0
package e2e_test

import (
	"bytes"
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

// toolNexus is a statefulNexus with keyed creates, exec tokens, VM holds and a
// reaper, as workfort.nexus.v1 describes them and Nexus does them.
type toolNexus struct {
	*statefulNexus
	mu       sync.Mutex
	attempts map[string][]string     // work item -> spawn attempts of its workers
	vms      map[string]*toolVM      // by ID
	drives   map[string]*toolDrive   // scratch drives, by ID
	keys     map[string]*keyedRecord // "<drives|vms> <idempotency key>", kept after a deletion
	tokens   map[string]string       // live token -> VM ID
	made     int                     // VMs and drives
	minted   int
	ahead    time.Duration    // how far the clock is ahead
	log      []string         // "revoke <VM ID>", "delete <VM ID>", "drop <drive ID>"
	creates  []map[string]any // bodies of POST /v1/keyed/vms
	driveReq []map[string]any
	attached []string // "<drive> <VM ID> ro|rw"
	// loseAnswer drops the answer of the next VM create after it was made.
	loseAnswer bool
	// before runs before the next keyed create of a drive or VM, then never again.
	before func(kind, key string, b map[string]any)
}

type toolVM struct {
	id, name, state string
	labels          any
	stoppedTTL      time.Duration
	stoppedAt       time.Time
	started         bool
	held            bool
	holdID          string
	generation      int
}

type toolDrive struct {
	id, name, key, vm string
	used              bool
	files             map[string]bool
}

type keyedRecord struct {
	request, id string
	pending     bool
}

func newToolNexus() *toolNexus {
	return &toolNexus{statefulNexus: newStatefulNexus(""), attempts: map[string][]string{}, vms: map[string]*toolVM{},
		drives: map[string]*toolDrive{}, keys: map[string]*keyedRecord{}, tokens: map[string]string{}}
}

func (n *toolNexus) now() time.Time { return time.Now().Add(n.ahead) }

func (n *toolNexus) find(ref string) *toolVM {
	for _, v := range n.vms {
		if v.id == ref || v.name == ref {
			return v
		}
	}
	return nil
}

func (n *toolNexus) drive(ref string) *toolDrive {
	for _, d := range n.drives {
		if d.id == ref || d.name == ref {
			return d
		}
	}
	return nil
}

func (n *toolNexus) addDrive(name, key string) *toolDrive {
	n.made++
	d := &toolDrive{id: fmt.Sprintf("drv-%d", n.made), name: name, key: key, files: map[string]bool{}}
	n.drives[d.id] = d
	return d
}

func (n *toolNexus) addVM(name string, labels any) *toolVM {
	n.made++
	v := &toolVM{id: fmt.Sprintf("tvm-%d", n.made), name: name, state: "stopped", labels: labels, stoppedAt: n.now()}
	n.vms[v.id] = v
	return v
}

func (n *toolNexus) deleteVM(v *toolVM) {
	n.revoke(v.id)
	delete(n.vms, v.id)
	for _, d := range n.drives {
		if d.vm == v.id {
			d.vm = ""
		}
	}
}

// reap moves the clock and then deletes what Nexus's reaper would.
func (n *toolNexus) reap(ahead time.Duration) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.ahead += ahead
	for _, v := range n.vms {
		if !v.held && v.state == "stopped" && v.stoppedTTL > 0 && n.now().Sub(v.stoppedAt) >= v.stoppedTTL {
			n.deleteVM(v)
		}
	}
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

func (v *toolVM) json() map[string]any {
	m := map[string]any{"id": v.id, "name": v.name, "state": v.state, "labels": v.labels}
	if v.started {
		m["started_at"] = "2026-01-01T00:00:00Z"
	}
	if v.generation > 0 {
		m["hold"] = v.hold()
	}
	return m
}

func (v *toolVM) hold() map[string]any {
	return map[string]any{"held": v.held, "generation": v.generation, "hold_id": v.holdID}
}

func (d *toolDrive) json() map[string]any {
	m := map[string]any{"id": d.id, "name": d.name, "mount_path": "/workspace"}
	if d.vm != "" {
		m["vm_id"], m["attachments"] = d.vm, []map[string]any{{"vm_id": d.vm}}
	}
	return m
}

// keyed answers a keyed create: at most one resource per key, also once it is gone.
func (n *toolNexus) keyed(kind string, b map[string]any, reply func(int, any)) {
	name, key := b["name"].(string), b["idempotency_key"].(string)
	refuse := func(code string) {
		reply(http.StatusConflict, map[string]any{"code": "PROVISIONING_ERROR_CODE_" + code, "message": "refused"})
	}
	if f := n.before; f != nil {
		n.before = nil
		f(kind, key, b)
	}
	raw, _ := json.Marshal(b)
	if rec := n.keys[kind+" "+key]; rec != nil {
		switch {
		case rec.request != string(raw):
			refuse("IDEMPOTENCY_CONFLICT")
		case rec.pending:
			refuse("OUTCOME_UNKNOWN")
		case kind == "drives" && n.drives[rec.id] != nil:
			reply(http.StatusCreated, map[string]any{"drive": n.drives[rec.id].json(), "revision": "1"})
		case kind == "vms" && n.vms[rec.id] != nil: // without a token
			reply(http.StatusCreated, map[string]any{"vm": n.vms[rec.id].json(), "revision": "1"})
		default:
			refuse("RESOURCE_CHANGED")
		}
		return
	}
	if kind == "drives" {
		if n.drive(name) != nil {
			refuse("RESOURCE_NAME_TAKEN")
			return
		}
		d := n.addDrive(name, key)
		n.keys[kind+" "+key] = &keyedRecord{request: string(raw), id: d.id}
		n.driveReq = append(n.driveReq, b)
		reply(http.StatusCreated, map[string]any{"drive": d.json(), "revision": "1"})
		return
	}
	if n.find(name) != nil {
		refuse("RESOURCE_NAME_TAKEN")
		return
	}
	v := n.addVM(name, b["labels"])
	ttl, _ := b["stopped_ttl_sec"].(float64)
	v.stoppedTTL = time.Duration(ttl) * time.Second
	n.keys[kind+" "+key] = &keyedRecord{request: string(raw), id: v.id}
	n.creates = append(n.creates, b)
	grant := n.mint(v.id)
	if n.loseAnswer {
		n.loseAnswer = false
		reply(http.StatusBadGateway, nil)
		return
	}
	reply(http.StatusCreated, map[string]any{"vm": v.json(), "revision": "1", "exec_token": grant})
}

// exec does "put <file>" and "get <file>" in the scratch drive.
func (n *toolNexus) exec(v *toolVM, b map[string]any) int {
	cmd, _ := b["cmd"].([]any)
	for _, d := range n.drives {
		if d.vm == v.id && len(cmd) == 2 {
			switch file := fmt.Sprint(cmd[1]); cmd[0] {
			case "put":
				d.files[file] = true
				return 0
			case "get":
				if d.files[file] {
					return 0
				}
			}
		}
	}
	if len(cmd) == 1 {
		return 0
	}
	return 1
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
	case r.Method == http.MethodPost && len(parts) == 3 && parts[1] == "keyed":
		n.keyed(parts[2], b, reply)
		return
	case r.Method == http.MethodPost && len(parts) == 5 && parts[1] == "keyed" && parts[4] == "conditional-delete":
		d := n.drives[parts[3]] // an ID, never a name
		switch {
		case d == nil:
			http.Error(w, "not found", http.StatusNotFound)
		case d.key != b["expected_idempotency_key"] || b["drive_id"] != d.id || fmt.Sprint(b["expected_revision"]) != "1":
			reply(http.StatusConflict, map[string]any{"code": "PROVISIONING_ERROR_CODE_RESOURCE_CHANGED"})
		case d.used:
			reply(http.StatusConflict, map[string]any{"code": "PROVISIONING_ERROR_CODE_RESOURCE_IN_USE"})
		default:
			n.log = append(n.log, "drop "+d.id)
			delete(n.drives, d.id)
			reply(http.StatusOK, map[string]any{"drive_id": d.id})
		}
		return
	case len(parts) >= 3 && parts[1] == "vms" && strings.HasPrefix(parts[2], "t"): // tool-..., tvm-...
		v := n.find(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		switch action := strings.Join(append([]string{r.Method}, parts[3:]...), " "); action {
		case "GET":
			reply(http.StatusOK, v.json())
		case "DELETE":
			n.log = append(n.log, "delete "+v.id)
			n.deleteVM(v)
			reply(http.StatusNoContent, nil)
		case "POST start":
			if v.held {
				reply(http.StatusConflict, map[string]any{"code": "held"})
				return
			}
			v.state, v.started = "running", true
			reply(http.StatusNoContent, nil)
		case "POST stop":
			v.state, v.stoppedAt = "stopped", n.now()
			reply(http.StatusNoContent, nil)
		case "POST hold":
			if !v.held {
				v.held, v.generation = true, v.generation+1
				v.holdID, _ = b["hold_id"].(string)
			}
			reply(http.StatusOK, v.hold())
		case "DELETE hold":
			if v.held && fmt.Sprint(b["generation"]) != fmt.Sprint(v.generation) {
				reply(http.StatusConflict, map[string]any{"code": "hold_generation"})
				return
			}
			v.held, v.holdID = false, ""
			reply(http.StatusOK, v.hold())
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
				if v.state != "running" {
					http.Error(w, "not running", http.StatusConflict)
					return
				}
				if n.exec(v, b) != 0 {
					http.Error(w, "exit code 1", http.StatusExpectationFailed)
					return
				}
				reply(http.StatusOK, map[string]any{"exit_code": 0})
			default:
				http.Error(w, "forbidden", http.StatusForbidden)
			}
		default:
			http.Error(w, "unexpected "+action, http.StatusTeapot)
		}
		return
	case len(parts) == 4 && parts[1] == "drives" && parts[3] == "attach" && strings.HasPrefix(fmt.Sprint(b["vm_id"]), "tvm-"):
		v, d := n.find(b["vm_id"].(string)), n.drive(parts[2])
		if v == nil || v.state == "running" || d != nil && d.vm != "" {
			http.Error(w, "can't attach", http.StatusConflict)
			return
		}
		if d != nil {
			d.vm, d.used = v.id, true
		}
		mode := map[bool]string{true: "ro", false: "rw"}[b["read_only"] == true]
		n.attached = append(n.attached, parts[2]+" "+v.id+" "+mode)
		reply(http.StatusOK, map[string]any{})
		return
	case len(parts) == 3 && parts[1] == "drives" && (strings.HasPrefix(parts[2], "tls-") || strings.HasPrefix(parts[2], "drv-")):
		d := n.drive(parts[2])
		switch {
		case d == nil:
			http.Error(w, "not found", http.StatusNotFound)
		case r.Method == http.MethodGet:
			reply(http.StatusOK, d.json())
		case d.vm != "":
			http.Error(w, "attached", http.StatusConflict)
		default:
			n.log = append(n.log, "drop "+d.id)
			delete(n.drives, d.id)
			reply(http.StatusNoContent, nil)
		}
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
func (e *toolEnv) exec(t *testing.T, vmID, token string, cmd ...string) int {
	t.Helper()
	if len(cmd) == 0 {
		cmd = []string{"true"}
	}
	body, err := json.Marshal(map[string]any{"cmd": cmd})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, e.url+"/v1/vms/"+vmID+"/exec", bytes.NewReader(body))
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
		if want := []string{e.nexus.drive(e.nexus.driveReq[0]["name"].(string)).id + " " + first.VMID + " rw", "id-deps " + first.VMID + " ro"}; !slices.Equal(e.nexus.attached, want) {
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

// toolVMEnds are the ways to end a worker.
var toolVMEnds = map[string]func(*testing.T, *toolEnv, string){
	"stop": func(t *testing.T, e *toolEnv, item string) {
		expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+item+"/worker/stop", nil, nil)
	},
	"restart": func(t *testing.T, e *toolEnv, item string) {
		expect(t, e.dev, http.StatusOK, "POST", "/v1/items/"+item+"/worker/restart", nil, nil)
	},
	"leave the step": func(t *testing.T, e *toolEnv, item string) { moveItem(t, e.dev, item, "trn_df_review") },
}

// left waits until Nexus has the given number of tool VMs and scratch drives.
func (e *toolEnv) left(t *testing.T, vms, drives int) {
	t.Helper()
	eventually(t, fmt.Sprintf("%d tool VMs and %d drives", vms, drives), func() (ok bool) {
		e.nexus.read(func() { ok = len(e.nexus.vms) == vms && len(e.nexus.drives) == drives })
		return ok
	})
}

// TestToolVM_RemovedWithWorker: whatever ends the worker revokes the token, then
// removes the VM and its drive by their IDs, and the attempt gets no other.
func TestToolVM_RemovedWithWorker(t *testing.T) {
	for name, end := range toolVMEnds {
		t.Run(name, func(t *testing.T) {
			e := newToolEnv(t)
			item, attempt := e.start(t)
			a := e.call(t, e.worker, http.StatusCreated, item, attempt)
			var drive string
			e.nexus.read(func() { drive = e.nexus.drive(e.nexus.driveReq[0]["name"].(string)).id })
			end(t, e, item)
			e.left(t, 0, 0)
			e.nexus.read(func() {
				if want := []string{"revoke " + a.VMID, "delete " + a.VMID, "drop " + drive}; !slices.Equal(e.nexus.log, want) {
					t.Errorf("Nexus saw %q, want %q", e.nexus.log, want)
				}
			})
			eventually(t, "the audit event", func() bool { return e.audited(t, "worker_tool_vm_removed") == 1 })
			e.call(t, e.worker, http.StatusForbidden, item, attempt)
			e.left(t, 0, 0)
		})
	}
}

// TestToolVM_HoldRevokesAndReleaseResumesSameAttempt: a hold on the worker ends the
// tokens and keeps the VM with its workspace, also past its stopped TTL. After the
// release, the same attempt goes on in it with a new token.
func TestToolVM_HoldRevokesAndReleaseResumesSameAttempt(t *testing.T) {
	for name, end := range toolVMEnds {
		for _, stopped := range []bool{false, true} { // the tool VM, while it is held
			t.Run(fmt.Sprintf("%s, stopped=%v", name, stopped), func(t *testing.T) {
				e := newToolEnv(t)
				item, attempt := e.start(t)
				a := e.call(t, e.worker, http.StatusCreated, item, attempt)
				if got := e.exec(t, a.VMID, a.Token, "put", "work.txt"); got != http.StatusOK {
					t.Fatalf("write to the workspace = %d", got)
				}

				var hold struct {
					ID         string `json:"hold_id"`
					Generation uint32 `json:"generation"`
				}
				expect(t, e.dev, http.StatusCreated, "POST", "/v1/holds", map[string]any{"target_kind": "worker", "target_id": "wkr_" + item, "reason": "e2e"}, &hold)
				eventually(t, "the hold of the tool VM", func() (held bool) {
					e.nexus.read(func() { v := e.nexus.vms[a.VMID]; held = v != nil && v.held && v.holdID == hold.ID })
					return held
				})
				if got := e.exec(t, a.VMID, a.Token); got != http.StatusUnauthorized {
					t.Errorf("exec while held = %d, want 401", got)
				}
				e.nexus.read(func() {
					if v := e.nexus.vms[a.VMID]; stopped {
						v.state, v.stoppedAt = "stopped", e.nexus.now()
					}
				})
				e.nexus.reap(time.Hour) // stopped_ttl_sec is 600
				e.call(t, e.worker, http.StatusConflict, item, attempt)
				e.nexus.read(func() {
					if len(e.nexus.tokens) != 0 || len(e.nexus.vms) != 1 || len(e.nexus.drives) != 1 {
						t.Fatalf("while held: %d tokens, %d VMs, %d drives; want 0, 1, 1", len(e.nexus.tokens), len(e.nexus.vms), len(e.nexus.drives))
					}
				})

				expect(t, e.dev, http.StatusOK, "POST", "/v1/holds/"+hold.ID+"/release", map[string]any{"generation": hold.Generation}, nil)
				eventually(t, "the release of the tool VM", func() (free bool) {
					e.nexus.read(func() { v := e.nexus.vms[a.VMID]; free = v != nil && !v.held && v.state == "running" })
					return free
				})
				e.nexus.reap(time.Hour)
				b := e.call(t, e.worker, http.StatusCreated, item, attempt)
				if b.VMID != a.VMID || b.Token == a.Token {
					t.Errorf("after the release: VM %s and same token = %v, want VM %s and a new token", b.VMID, b.Token == a.Token, a.VMID)
				}
				if old, now := e.exec(t, a.VMID, a.Token), e.exec(t, b.VMID, b.Token, "get", "work.txt"); old != http.StatusUnauthorized || now != http.StatusOK {
					t.Errorf("exec with the old token = %d, read of the earlier file = %d", old, now)
				}
				e.nexus.read(func() {
					if len(e.nexus.creates) != 1 || len(e.nexus.driveReq) != 1 {
						t.Errorf("%d VM and %d drive creates, want one each", len(e.nexus.creates), len(e.nexus.driveReq))
					}
				})
				end(t, e, item)
				e.left(t, 0, 0)
			})
		}
	}
}

// TestToolVM_HeldWorkerEnds: a tool VM that is held goes with its worker, too.
func TestToolVM_HeldWorkerEnds(t *testing.T) {
	e := newToolEnv(t)
	item, attempt := e.start(t)
	a := e.call(t, e.worker, http.StatusCreated, item, attempt)
	expect(t, e.dev, http.StatusCreated, "POST", "/v1/holds", map[string]any{"target_kind": "worker", "target_id": "wkr_" + item, "reason": "e2e"}, nil)
	eventually(t, "the hold of the tool VM", func() (held bool) {
		e.nexus.read(func() { held = e.nexus.vms[a.VMID].held })
		return held
	})
	toolVMEnds["stop"](t, e, item)
	e.left(t, 0, 0)
}

// TestToolVMKeyedConflictPreservesExistingDrive: a refused keyed create proves
// nothing about who owns what has the name. Neither the retry nor the cleanup
// deletes it, nothing is made twice, and the item's next attempt gets a tool VM.
func TestToolVMKeyedConflictPreservesExistingDrive(t *testing.T) {
	for name, tc := range map[string]struct {
		// prepare changes Nexus before the attempt's first keyed create.
		prepare func(n *toolNexus, kind, key string, b map[string]any)
		// drives and vms are how many of the prepared ones have to stay.
		drives, vms int
	}{
		"RESOURCE_NAME_TAKEN": {func(n *toolNexus, _, _ string, b map[string]any) {
			n.addDrive(b["name"].(string), "someone-else")
		}, 1, 0},
		"RESOURCE_NAME_TAKEN by a drive in use": {func(n *toolNexus, _, _ string, b map[string]any) {
			d := n.addDrive(b["name"].(string), "someone-else")
			d.vm, d.used = n.addVM("other", nil).id, true
		}, 1, 1},
		"OUTCOME_UNKNOWN": {func(n *toolNexus, kind, key string, b map[string]any) {
			raw, _ := json.Marshal(b)
			n.keys[kind+" "+key] = &keyedRecord{request: string(raw), pending: true}
			n.addDrive(b["name"].(string), "") // Nexus can't tell whose it is
		}, 1, 0},
		"IDEMPOTENCY_CONFLICT": {func(n *toolNexus, kind, key string, b map[string]any) {
			n.keys[kind+" "+key] = &keyedRecord{request: "another request", id: n.addDrive(b["name"].(string), "someone-else").id}
		}, 1, 0},
		"RESOURCE_CHANGED": {func(n *toolNexus, kind, key string, b map[string]any) {
			raw, _ := json.Marshal(b)
			n.keys[kind+" "+key] = &keyedRecord{request: string(raw), id: "drv-gone"}
			n.addDrive(b["name"].(string), "someone-else") // took the name since
		}, 1, 0},
		"a VM with the name": {func(n *toolNexus, _, _ string, b map[string]any) {
			n.before = func(_, _ string, b map[string]any) { n.addVM(b["name"].(string), nil) }
		}, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newToolEnv(t)
			item, attempt := e.start(t)
			e.nexus.read(func() {
				e.nexus.before = func(kind, key string, b map[string]any) { tc.prepare(e.nexus, kind, key, b) }
			})
			for range 2 {
				e.call(t, e.worker, http.StatusConflict, item, attempt)
			}
			e.nexus.read(func() {
				if len(e.nexus.creates) != 0 || len(e.nexus.log) != 0 {
					t.Fatalf("after the refusals: %d VM creates, and Nexus saw %q", len(e.nexus.creates), e.nexus.log)
				}
			})

			toolVMEnds["restart"](t, e, item)
			next := e.attempt(t, item, 2)
			e.left(t, tc.vms, tc.drives)
			if name == "a VM with the name" {
				e.call(t, e.worker, http.StatusConflict, item, next) // until its owner removes it
				toolVMEnds["stop"](t, e, item)
				e.left(t, tc.vms, tc.drives)
				return
			}
			a := e.call(t, e.worker, http.StatusCreated, item, next)
			if got := e.exec(t, a.VMID, a.Token); got != http.StatusOK {
				t.Errorf("exec in the next attempt's VM = %d", got)
			}
			toolVMEnds["stop"](t, e, item)
			e.left(t, tc.vms, tc.drives)
		})
	}
}

// A tool VM that somebody else deleted isn't replaced within the attempt, and its
// drive, which is the attempt's, goes with the worker.
func TestToolVM_DeletedVMIsNotReplaced(t *testing.T) {
	e := newToolEnv(t)
	item, attempt := e.start(t)
	a := e.call(t, e.worker, http.StatusCreated, item, attempt)
	e.nexus.read(func() { e.nexus.deleteVM(e.nexus.vms[a.VMID]) })
	for range 2 {
		e.call(t, e.worker, http.StatusConflict, item, attempt)
	}
	e.nexus.read(func() {
		if len(e.nexus.creates) != 1 || len(e.nexus.driveReq) != 1 || len(e.nexus.drives) != 1 {
			t.Errorf("%d VM and %d drive creates, %d drives; want one each", len(e.nexus.creates), len(e.nexus.driveReq), len(e.nexus.drives))
		}
	})
	toolVMEnds["restart"](t, e, item)
	next := e.attempt(t, item, 2)
	e.left(t, 0, 0)
	if b := e.call(t, e.worker, http.StatusCreated, item, next); b.VMID == a.VMID {
		t.Error("the next attempt got the deleted VM")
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
