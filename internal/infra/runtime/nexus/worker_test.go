// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// statefulNexus is a minimal in-memory model of the Nexus VM/drive API
// subset the worker launcher uses: name-or-ID resolution, exclusive drive
// attachment, clone rules for attached
// sources (allow_live), stop/delete state rules.
type statefulNexus struct {
	// shares and shareMounts are what the answer to a VM create says.
	shares      []string
	shareMounts []map[string]any
	envPatches  []string // "<VM state> <body>"
	failEnv     bool     // PATCH /v1/vms/{id}/env fails

	mu        sync.Mutex
	drives    map[string]*fakeDrive // by name
	vms       map[string]*fakeVM    // by name
	nextID    int
	failStart bool
	// failures maps "METHOD /path-ref[/action]" to a forced 500.
	failures map[string]bool
	// refuseVM, when set, is the 403 detail that answers POST /v1/vms.
	refuseVM string
	// unavailable maps "create" and "start" to the 503 body that answers
	// POST /v1/vms and POST /v1/vms/{id}/start.
	unavailable map[string]string
	// deviceStatus, when set, answers a POST /v1/vms that asks for
	// remote_devices (409 leased, 404 no device, 403 denied).
	deviceStatus int
	// devices answers GET /v1/remote-devices; deviceLists counts its reads.
	devices     []map[string]any
	deviceLists int
	// noFolder, when set, is the 400 that answers the create, or with
	// noFolderAtStart the start, of a VM.
	noFolder        string
	noFolderAtStart bool
	lastVM          map[string]any // last POST /v1/vms body
	lastVMRaw       string         // the same, as sent
	// stopBodies are the bodies of the stop requests; stopLog is what a VM
	// prints when it is asked to stop.
	stopBodies []string
	stopLog    string
	// lookups and cloned are the drive references looked up and cloned.
	lookups, cloned []string
	srv             *httptest.Server
}

type fakeDrive struct {
	ID, Name, MountPath, VMID string
	ReadOnly                  bool
}

type fakeVM struct {
	ID, Name, State string
	Logs            string
}

func newStatefulNexus(t *testing.T, drives ...string) *statefulNexus {
	t.Helper()
	n := &statefulNexus{drives: map[string]*fakeDrive{}, vms: map[string]*fakeVM{}}
	for _, d := range drives {
		n.drives[d] = &fakeDrive{ID: "d_" + d, Name: d, MountPath: "/" + d}
	}
	n.srv = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *statefulNexus) id(prefix string) string {
	n.nextID++
	return prefix + strings.Repeat("x", n.nextID)
}

func (n *statefulNexus) drive(ref string) *fakeDrive {
	if d, ok := n.drives[ref]; ok {
		return d
	}
	for _, d := range n.drives {
		if d.ID == ref {
			return d
		}
	}
	return nil
}

func (n *statefulNexus) vm(ref string) *fakeVM {
	if v, ok := n.vms[ref]; ok {
		return v
	}
	for _, v := range n.vms {
		if v.ID == ref {
			return v
		}
	}
	return nil
}

// stopped reports a known, non-running VM. Like Nexus, a drive held by an
// unknown VM does not count as safe to clone.
func (n *statefulNexus) stopped(ref string) bool {
	v := n.vm(ref)
	return v != nil && v.State != "running"
}

// hold attaches a drive to a running VM, like a live Team Lead.
func (n *statefulNexus) hold(drive string, readOnly bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.vms["lead"] = &fakeVM{ID: "vm_lead", Name: "lead", State: "running"}
	n.drives[drive].VMID, n.drives[drive].ReadOnly = "vm_lead", readOnly
}

func (n *statefulNexus) serve(w http.ResponseWriter, r *http.Request) {
	n.mu.Lock()
	defer n.mu.Unlock()
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/") // v1, kind, id, action
	writeJSON := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if n.failures[r.Method+" "+r.URL.Path] {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/drives/clone":
		var b struct {
			SourceVolumeRef string `json:"source_volume_ref"`
			Name            string `json:"name"`
			AllowLive       bool   `json:"allow_live"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		n.cloned = append(n.cloned, b.SourceVolumeRef)
		src := n.drive(b.SourceVolumeRef)
		switch {
		case src == nil:
			http.Error(w, "not found", http.StatusNotFound)
		case src.VMID != "" && !src.ReadOnly && !b.AllowLive && !n.stopped(src.VMID):
			http.Error(w, "source attached", http.StatusConflict)
		case n.drives[b.Name] != nil:
			http.Error(w, "already exists", http.StatusConflict)
		default:
			d := &fakeDrive{ID: n.id("d_"), Name: b.Name, MountPath: src.MountPath}
			n.drives[b.Name] = d
			writeJSON(http.StatusCreated, map[string]string{"id": d.ID, "node_id": "node-1"})
		}
	case len(parts) == 4 && parts[1] == "drives" && parts[3] == "attach" && r.Method == http.MethodPost:
		var b struct {
			VMID     string `json:"vm_id"`
			ReadOnly bool   `json:"read_only"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		d, v := n.drive(parts[2]), n.vm(b.VMID)
		switch {
		case d == nil || v == nil:
			http.Error(w, "not found", http.StatusNotFound)
		case d.VMID != "":
			http.Error(w, "drive attached", http.StatusConflict)
		default:
			d.VMID, d.ReadOnly = v.ID, b.ReadOnly
			w.WriteHeader(http.StatusOK)
		}
	case len(parts) == 3 && parts[1] == "drives" && r.Method == http.MethodGet:
		n.lookups = append(n.lookups, parts[2])
		d := n.drive(parts[2])
		if d == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeJSON(http.StatusOK, map[string]string{"id": d.ID, "name": d.Name, "mount_path": d.MountPath})
	case len(parts) == 3 && parts[1] == "drives" && r.Method == http.MethodDelete:
		d := n.drive(parts[2])
		switch {
		case d == nil:
			http.Error(w, "not found", http.StatusNotFound)
		case d.VMID != "":
			http.Error(w, "drive attached", http.StatusConflict)
		default:
			delete(n.drives, d.Name)
			w.WriteHeader(http.StatusNoContent)
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
		var b map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		name, _ := b["name"].(string)
		if body, ok := n.unavailable["create"]; ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, body)
			return
		}
		if n.refuseVM != "" {
			writeJSON(http.StatusForbidden, map[string]any{"title": "Forbidden", "status": 403, "detail": n.refuseVM})
			return
		}
		if n.noFolder != "" && !n.noFolderAtStart {
			writeJSON(http.StatusBadRequest, map[string]any{"title": "Bad Request", "status": 400, "detail": n.noFolder})
			return
		}
		// The only virtual network, addressable by name or ID.
		if ref, ok := b["network_id"]; ok && ref != "workfort" && ref != "net_wf" {
			http.Error(w, "network not found", http.StatusNotFound)
			return
		}
		if n.vms[name] != nil {
			http.Error(w, "already exists", http.StatusConflict)
			return
		}
		devices, _ := b["remote_devices"].([]any)
		if len(devices) > 0 && n.deviceStatus != 0 {
			http.Error(w, "remote device refused", n.deviceStatus)
			return
		}
		n.lastVM, n.lastVMRaw = b, string(raw)
		v := &fakeVM{ID: n.id("vm_"), Name: name, State: "created"}
		n.vms[name] = v
		if len(devices) > 0 {
			sel, _ := devices[0].(map[string]any)
			n.devices = []map[string]any{
				{"id": "rdev_0", "kind": sel["kind"], "owner": sel["owner"], "serial": "FREE", "lease": nil},
				{"id": "rdev_2", "kind": sel["kind"], "owner": "sub-other", "serial": "OTHER",
					"lease": map[string]any{"lease_id": "lse_2", "vm_id": "vm_other", "leased_at": "2026-12-19T20:00:00Z"}},
				{"id": "rdev_1", "kind": sel["kind"], "owner": sel["owner"], "serial": "R5CT", "label": "Pixel 5",
					"lease": map[string]any{"lease_id": "lse_1", "vm_id": v.ID, "leased_at": "2026-12-19T20:00:00Z"}},
			}
		}
		// Like Nexus, the answer says nothing about the VM's remote devices.
		writeJSON(http.StatusCreated, map[string]any{"id": v.ID, "shares": n.shares, "share_mounts": n.shareMounts})
	case len(parts) == 2 && parts[1] == "remote-devices" && r.Method == http.MethodGet:
		n.deviceLists++
		writeJSON(http.StatusOK, map[string]any{"devices": n.devices})
	case len(parts) == 3 && parts[1] == "vms" && r.Method == http.MethodGet:
		v := n.vm(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		writeJSON(http.StatusOK, map[string]string{"id": v.ID, "name": v.Name, "state": v.State})
	case len(parts) == 4 && parts[1] == "vms" && parts[3] == "logs" && r.Method == http.MethodGet:
		v := n.vm(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, v.Logs)
	case len(parts) == 4 && parts[1] == "vms" && parts[3] == "env" && r.Method == http.MethodPatch:
		v := n.vm(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if n.failEnv {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		n.envPatches = append(n.envPatches, v.State+" "+string(raw))
		writeJSON(http.StatusOK, map[string]any{"id": v.ID})
	case len(parts) == 4 && parts[1] == "vms" && r.Method == http.MethodPost:
		v := n.vm(parts[2])
		if v == nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		switch parts[3] {
		case "start":
			if n.noFolder != "" {
				writeJSON(http.StatusBadRequest, map[string]any{"title": "Bad Request", "status": 400, "detail": n.noFolder})
				return
			}
			if body, ok := n.unavailable["start"]; ok {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, body)
				return
			}
			if n.failStart {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			v.State = "running"
		case "stop":
			b, _ := io.ReadAll(r.Body)
			n.stopBodies = append(n.stopBodies, string(b))
			if v.State != "running" {
				http.Error(w, "invalid state transition", http.StatusConflict)
				return
			}
			v.State = "stopped"
			v.Logs += n.stopLog
		}
		w.WriteHeader(http.StatusOK)
	case len(parts) == 3 && parts[1] == "vms" && r.Method == http.MethodDelete:
		v := n.vm(parts[2])
		switch {
		case v == nil:
			http.Error(w, "not found", http.StatusNotFound)
		default: // like Nexus, delete stops a running VM itself
			for _, d := range n.drives {
				if d.VMID == v.ID {
					d.VMID, d.ReadOnly = "", false
				}
			}
			delete(n.vms, v.Name)
			w.WriteHeader(http.StatusNoContent)
		}
	default:
		http.Error(w, "unhandled "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func workerSpec(node string) domain.WorkerSpec {
	return domain.WorkerSpec{
		WorkItemID: "wi_6a4d6f5f", InstanceID: "ins_1",
		MasterDrive: "flow-state", SecretsDrive: "flow-secrets",
		NodeURL: node, Image: "localhost/adjutant-acp-dev:v0.9.0",
		Env:    map[string]string{"ADJUTANT_SHARKFIN_HANDLE": "", "ADJUTANT_ACP_MODE": "claude-agent-acp"},
		Shares: []string{"workfort-auth-claude"},

		Resources: domain.UnlimitedWorkerResources(),
	}
}

// checkLabels checks the labels of the last VM create, for a worker of workerSpec.
func checkLabels(t *testing.T, n *statefulNexus) {
	t.Helper()
	want := map[string]any{"flow.item": "wi_6a4d6f5f", "flow.instance": "ins_1"}
	if got := n.lastVM["labels"]; !reflect.DeepEqual(got, want) {
		t.Errorf("vm labels = %v, want %v", got, want)
	}
}

func TestWorker_SpawnAndTeardown(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	ctx := context.Background()

	h, err := d.SpawnWorker(ctx, workerSpec(n.srv.URL))
	if err != nil {
		t.Fatalf("SpawnWorker: %v", err)
	}
	if h.VMName != "worker-wi-6a4d6f5f" || h.WorkDrive != "wrk-wi-6a4d6f5f" || h.SecretsDrive != "sec-wi-6a4d6f5f" || h.Node != n.srv.URL {
		t.Fatalf("handle = %+v", h)
	}
	vm := n.vms["worker-wi-6a4d6f5f"]
	if vm == nil || vm.State != "running" {
		t.Fatalf("worker vm not running: %+v", vm)
	}
	for _, name := range []string{"wrk-wi-6a4d6f5f", "sec-wi-6a4d6f5f"} {
		if dr := n.drives[name]; dr == nil || dr.VMID != vm.ID {
			t.Fatalf("drive %s not attached to worker: %+v", name, dr)
		}
	}
	if !n.drives["sec-wi-6a4d6f5f"].ReadOnly {
		t.Fatalf("secrets clone must be attached read-only")
	}
	if n.drives["wrk-wi-6a4d6f5f"].ReadOnly {
		t.Fatalf("work clone must stay read-write")
	}
	if n.drives["sec-wi-6a4d6f5f"].MountPath != "/flow-secrets" {
		t.Fatalf("secrets clone must inherit source mount path")
	}
	if _, tagged := n.lastVM["tags"]; tagged {
		t.Fatalf("worker VM must be untagged (reapable), got tags=%v", n.lastVM["tags"])
	}
	checkLabels(t, n)
	if img := n.lastVM["image"]; img != "localhost/adjutant-acp-dev:v0.9.0" {
		t.Fatalf("image = %v", img)
	}
	env, _ := n.lastVM["env"].(map[string]any)
	if v, ok := env["ADJUTANT_SHARKFIN_HANDLE"]; !ok || v != "" || env["ADJUTANT_ACP_MODE"] != "claude-agent-acp" {
		t.Fatalf("env = %v", env)
	}
	if shares, _ := n.lastVM["shares"].([]any); len(shares) != 1 || shares[0] != "workfort-auth-claude" {
		t.Fatalf("shares = %v", n.lastVM["shares"])
	}

	// Idempotent spawn returns the running worker without new resources.
	h2, err := d.SpawnWorker(ctx, workerSpec(""))
	if err != nil || h2.VMID != vm.ID {
		t.Fatalf("second SpawnWorker = %+v, %v; want same vm %s", h2, err, vm.ID)
	}

	// Teardown removes everything, works without a recorded node (sweep)
	// on a fresh driver (simulating a Flow restart), and is repeatable.
	fresh := New(Config{BaseURLs: []string{n.srv.URL}})
	if err := fresh.TeardownWorker(ctx, "wi_6a4d6f5f", ""); err != nil {
		t.Fatalf("TeardownWorker: %v", err)
	}
	if len(n.vms) != 0 || n.drives["wrk-wi-6a4d6f5f"] != nil || n.drives["sec-wi-6a4d6f5f"] != nil {
		t.Fatalf("leftovers: vms=%v drives=%v", n.vms, n.drives)
	}
	if n.drives["flow-state"] == nil || n.drives["flow-secrets"] == nil {
		t.Fatal("teardown must never touch the source drives")
	}
	if err := fresh.TeardownWorker(ctx, "wi_6a4d6f5f", ""); err != nil {
		t.Fatalf("repeat TeardownWorker: %v", err)
	}
}

func TestWorker_RespawnClearsStaleState(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	ctx := context.Background()
	// Leftovers from a crashed earlier attempt: a stopped VM holding the work
	// clone and an orphaned secrets clone.
	n.vms["worker-wi-6a4d6f5f"] = &fakeVM{ID: "vm_old", Name: "worker-wi-6a4d6f5f", State: "stopped"}
	n.drives["wrk-wi-6a4d6f5f"] = &fakeDrive{ID: "d_oldw", Name: "wrk-wi-6a4d6f5f", VMID: "vm_old"}
	n.drives["sec-wi-6a4d6f5f"] = &fakeDrive{ID: "d_olds", Name: "sec-wi-6a4d6f5f"}

	h, err := d.SpawnWorker(ctx, workerSpec(""))
	if err != nil {
		t.Fatalf("SpawnWorker over stale state: %v", err)
	}
	if h.VMID == "vm_old" || n.vms["worker-wi-6a4d6f5f"].State != "running" {
		t.Fatalf("expected a fresh running vm, got %+v", h)
	}
}

func TestWorker_RollbackOnStartFailure(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	n.failStart = true
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	if _, err := d.SpawnWorker(context.Background(), workerSpec("")); err == nil {
		t.Fatal("expected start failure")
	}
	if len(n.vms) != 0 || len(n.drives) != 2 {
		t.Fatalf("rollback left vms=%v drives=%v", n.vms, n.drives)
	}
}

func TestWorker_RollbackOnMissingSecrets(t *testing.T) {
	n := newStatefulNexus(t, "flow-state")
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	_, err := d.SpawnWorker(context.Background(), workerSpec(n.srv.URL))
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if len(n.drives) != 1 || len(n.vms) != 0 {
		t.Fatalf("rollback left drives=%v vms=%v", n.drives, n.vms)
	}
}

func TestWorker_SourceAttachedConflict(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	n.drives["flow-state"].VMID = "vm_lead" // warm drive mounted on a long-lived VM
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	_, err := d.SpawnWorker(context.Background(), workerSpec(""))
	if !errors.Is(err, domain.ErrInvalidState) {
		t.Fatalf("err = %v, want ErrInvalidState", err)
	}
}

func TestWorker_PlacementFailsOverToNodeHoldingMaster(t *testing.T) {
	a := newStatefulNexus(t)                               // no source drives
	b := newStatefulNexus(t, "flow-state", "flow-secrets") // holds them
	d := New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}})
	h, err := d.SpawnWorker(context.Background(), workerSpec(""))
	if err != nil {
		t.Fatalf("SpawnWorker: %v", err)
	}
	if h.Node != b.srv.URL || len(a.vms) != 0 {
		t.Fatalf("placed on %s, want %s", h.Node, b.srv.URL)
	}
}

func TestWorker_RejectsUnconfiguredNode(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	ctx := context.Background()
	if _, err := d.SpawnWorker(ctx, workerSpec("http://evil.example:8377")); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("spawn err = %v, want ErrValidation", err)
	}
	if err := d.TeardownWorker(ctx, "wi_1", "http://evil.example:8377"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("teardown err = %v, want ErrValidation", err)
	}
	if _, err := d.SpawnWorker(ctx, domain.WorkerSpec{WorkItemID: "wi_1"}); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("missing drives err = %v, want ErrValidation", err)
	}
}

func TestWorker_StrictTeardownReportsUnreachableNode(t *testing.T) {
	n := newStatefulNexus(t)
	url := n.srv.URL
	n.srv.Close()
	d := New(Config{BaseURLs: []string{url}})
	if err := d.TeardownWorker(context.Background(), "wi_1", url); err == nil {
		t.Fatal("expected teardown on an unreachable pinned node to fail")
	}
}

func TestWorker_CloneOfLiveDrives(t *testing.T) {
	for _, tc := range []struct {
		name      string
		held      string
		readOnly  bool
		allowLive bool
		wantErr   bool
	}{
		{name: "live master with allow_live", held: "flow-state", allowLive: true},
		{name: "live master without allow_live", held: "flow-state", wantErr: true},
		{name: "read-only secrets holder", held: "flow-secrets", readOnly: true, allowLive: true},
		{name: "read-write secrets holder is never cloned live", held: "flow-secrets", allowLive: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			n.hold(tc.held, tc.readOnly)
			d := New(Config{BaseURLs: []string{n.srv.URL}})
			spec := workerSpec("")
			spec.AllowLiveMaster = tc.allowLive

			_, err := d.SpawnWorker(context.Background(), spec)
			if (err != nil) != tc.wantErr {
				t.Fatalf("SpawnWorker err = %v, wantErr %v", err, tc.wantErr)
			}
			if tc.wantErr && len(n.drives) != 2 {
				t.Fatalf("clones left behind: %d drives", len(n.drives))
			}
		})
	}
}

func TestWorker_Sizing(t *testing.T) {
	keys := []string{"cores", "memory_gib", "root_size", "idle_timeout_sec", "max_duration_sec"}

	t.Run("sent when set", func(t *testing.T) {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		spec := workerSpec("")
		spec.WorkerSizing = domain.WorkerSizing{Cores: 6, MemoryGiB: 6, RootSize: "10G", IdleTimeoutSec: 900, MaxDurationSec: 3600}
		if _, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec); err != nil {
			t.Fatalf("SpawnWorker: %v", err)
		}
		want := []any{float64(6), float64(6), "10G", float64(900), float64(3600)}
		for i, k := range keys {
			if n.lastVM[k] != want[i] {
				t.Errorf("%s = %v, want %v", k, n.lastVM[k], want[i])
			}
		}
	})

	t.Run("omitted when unset", func(t *testing.T) {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		if _, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), workerSpec("")); err != nil {
			t.Fatalf("SpawnWorker: %v", err)
		}
		for _, k := range keys {
			if v, ok := n.lastVM[k]; ok {
				t.Errorf("%s must be omitted, got %v", k, v)
			}
		}
	})

	t.Run("negative rejected before any resource", func(t *testing.T) {
		for _, sizing := range []domain.WorkerSizing{
			{Cores: -1}, {MemoryGiB: -1}, {IdleTimeoutSec: -1}, {MaxDurationSec: -1},
		} {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			spec := workerSpec("")
			spec.WorkerSizing = sizing
			_, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
			if !errors.Is(err, domain.ErrValidation) {
				t.Errorf("%+v: err = %v, want ErrValidation", sizing, err)
			}
			if len(n.drives) != 2 || len(n.vms) != 0 {
				t.Errorf("%+v: resources created", sizing)
			}
		}
	})
}

func TestWorker_Network(t *testing.T) {
	for _, tc := range []struct {
		name, network string
		wantErr       bool
	}{
		{name: "unset is omitted"},
		{name: "by name", network: "workfort"},
		{name: "by id", network: "net_wf"},
		{name: "unknown fails without leftovers", network: "nope", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			spec := workerSpec("")
			spec.NetworkID = tc.network
			_, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
			if tc.wantErr {
				if err == nil || len(n.vms) != 0 || len(n.drives) != 2 {
					t.Fatalf("err = %v, vms = %d, drives = %d; want failure and cleanup", err, len(n.vms), len(n.drives))
				}
				return
			}
			if err != nil {
				t.Fatalf("SpawnWorker: %v", err)
			}
			got, sent := n.lastVM["network_id"]
			if sent != (tc.network != "") || (sent && got != tc.network) {
				t.Fatalf("network_id = %v (sent %v), want %q", got, sent, tc.network)
			}
		})
	}
}

func TestWorker_TeardownFailures(t *testing.T) {
	const (
		stop    = "POST /v1/vms/worker-wi-6a4d6f5f/stop"
		delVM   = "DELETE /v1/vms/worker-wi-6a4d6f5f"
		delWork = "DELETE /v1/drives/wrk-wi-6a4d6f5f"
	)
	for _, tc := range []struct {
		name       string
		fail       []string
		wantInErr  []string // empty: teardown succeeds
		wantVMs    int
		wantDrives int // includes the two source drives
	}{
		{name: "failed stop still deletes", fail: []string{stop}, wantDrives: 2},
		{
			name: "failed vm delete still tries both drives", fail: []string{delVM},
			wantInErr: []string{"delete vm", "delete drive wrk-", "delete drive sec-"},
			wantVMs:   1, wantDrives: 4,
		},
		{
			name: "stop and delete both reported", fail: []string{stop, delVM},
			wantInErr: []string{"delete vm", "stop also failed"},
			wantVMs:   1, wantDrives: 4,
		},
		{
			name: "one failed drive does not keep the other", fail: []string{delWork},
			wantInErr:  []string{"delete drive wrk-"},
			wantDrives: 3,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			d := New(Config{BaseURLs: []string{n.srv.URL}})
			ctx := context.Background()
			if _, err := d.SpawnWorker(ctx, workerSpec("")); err != nil {
				t.Fatalf("SpawnWorker: %v", err)
			}
			n.failures = map[string]bool{}
			for _, f := range tc.fail {
				n.failures[f] = true
			}

			err := d.TeardownWorker(ctx, "wi_6a4d6f5f", "")
			if (err != nil) != (len(tc.wantInErr) > 0) {
				t.Fatalf("TeardownWorker err = %v", err)
			}
			for _, want := range tc.wantInErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error lacks %q: %v", want, err)
				}
			}
			if len(n.vms) != tc.wantVMs || len(n.drives) != tc.wantDrives {
				t.Errorf("left vms=%d drives=%d, want %d and %d", len(n.vms), len(n.drives), tc.wantVMs, tc.wantDrives)
			}
		})
	}
}

func TestWorker_VMLimitIsCapacityError(t *testing.T) {
	ctx := context.Background()
	a := newStatefulNexus(t, "flow-state", "flow-secrets")
	a.refuseVM = "vm count quota exceeded (17 > 16)"
	d := New(Config{BaseURLs: []string{a.srv.URL}})

	_, err := d.SpawnWorker(ctx, workerSpec(""))
	var full *domain.WorkerCapacityError
	if !errors.As(err, &full) || !errors.Is(err, domain.ErrWorkerCapacity) || len(full.Nodes) != 1 || full.Nodes[0] != a.srv.URL {
		t.Fatalf("err = %v, want a capacity error for %s", err, a.srv.URL)
	}
	if len(a.drives) != 2 {
		t.Fatalf("clones not rolled back: %v", a.drives)
	}

	// The status alone means nothing: other 403s are permission errors.
	a.refuseVM = "image not permitted"
	if _, err := d.SpawnWorker(ctx, workerSpec("")); err == nil || errors.Is(err, domain.ErrWorkerCapacity) {
		t.Fatalf("permission error = %v, must not be a capacity error", err)
	}

	// A full node is passed over for one with room, but a node that cannot
	// host the worker does not hide that the other one is full.
	a.refuseVM = "vm count quota exceeded (17 > 16)"
	b := newStatefulNexus(t, "flow-state", "flow-secrets")
	d = New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}})
	if h, err := d.SpawnWorker(ctx, workerSpec("")); err != nil || h.Node != b.srv.URL {
		t.Fatalf("placed on %q, %v; want %s", h.Node, err, b.srv.URL)
	}
	d = New(Config{BaseURLs: []string{a.srv.URL, newStatefulNexus(t).srv.URL}})
	if _, err := d.SpawnWorker(ctx, workerSpec("")); !errors.As(err, &full) || len(full.Nodes) != 1 || full.Nodes[0] != a.srv.URL {
		t.Fatalf("err = %v, want a capacity error for %s only", err, a.srv.URL)
	}
}

// Nexus answers 503 both when the node is short of memory, which passes, and
// when it is down. Only the first one is a capacity error.
func TestWorker_NodeShortOfMemoryIsCapacityError(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		body string
		full bool
	}{
		"code":                  {`{"title":"Service Unavailable","status":503,"detail":"no room","code":"insufficient_capacity"}`, true},
		"detail, v0.54 to 0.56": {`{"title":"Service Unavailable","status":503,"detail":"insufficient capacity: /dev/shm has 1 GiB free"}`, true},
		"down":                  {`{"title":"Service Unavailable","status":503,"detail":"containerd unavailable"}`, false},
		"down, mentions it":     {`{"title":"Service Unavailable","status":503,"detail":"containerd: insufficient capacity"}`, false},
		"not JSON":              {"insufficient capacity", false},
		"empty":                 {"", false},
	} {
		for _, call := range []string{"create", "start"} {
			t.Run(name+"/"+call, func(t *testing.T) {
				a := newStatefulNexus(t, "flow-state", "flow-secrets")
				a.unavailable = map[string]string{call: tc.body}
				_, err := New(Config{BaseURLs: []string{a.srv.URL}}).SpawnWorker(ctx, workerSpec(""))
				var full *domain.WorkerCapacityError
				if got := errors.As(err, &full); got != tc.full || errors.Is(err, domain.ErrRuntimeUnavailable) == tc.full {
					t.Fatalf("err = %v, want capacity error: %v", err, tc.full)
				}
				if tc.full && (len(full.Nodes) != 1 || full.Nodes[0] != a.srv.URL) {
					t.Fatalf("full nodes = %v", full.Nodes)
				}
				if len(a.vms) != 0 || len(a.drives) != 2 {
					t.Fatalf("not rolled back: vms %v, drives %v", a.vms, a.drives)
				}
				if !tc.full {
					return
				}
				b := newStatefulNexus(t, "flow-state", "flow-secrets")
				h, err := New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}}).SpawnWorker(ctx, workerSpec(""))
				if err != nil || h.Node != b.srv.URL {
					t.Fatalf("placed on %q, %v; want the node with room", h.Node, err)
				}
			})
		}
	}
}

func TestWorker_SpawnOnUnreachableNodeIsUnavailable(t *testing.T) {
	n := newStatefulNexus(t)
	n.srv.Close()
	d := New(Config{BaseURLs: []string{n.srv.URL}})
	if _, err := d.SpawnWorker(context.Background(), workerSpec("")); !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("err = %v, want ErrRuntimeUnavailable", err)
	}
}

func TestWorker_StopKeepsLogUntilTeardown(t *testing.T) {
	const item, stop = "wi_6a4d6f5f", "POST /v1/vms/worker-wi-6a4d6f5f/stop"
	empty := newStatefulNexus(t)
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{empty.srv.URL, n.srv.URL}})
	ctx := context.Background()
	if err := d.StopWorker(ctx, item, "", domain.WorkerStopGrace); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no worker: err = %v", err)
	}
	if err := d.StopWorker(ctx, " ", "", domain.WorkerStopGrace); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("no item: err = %v", err)
	}
	if _, err := d.SpawnWorker(ctx, workerSpec(n.srv.URL)); err != nil {
		t.Fatal(err)
	}
	vm := n.vms["worker-wi-6a4d6f5f"]
	vm.Logs, n.stopLog = "working\n", "summary\n"

	n.failures = map[string]bool{stop: true}
	if err := d.StopWorker(ctx, item, "", domain.WorkerStopGrace); err == nil || vm.State != "running" {
		t.Fatalf("failed stop: err = %v, state = %s", err, vm.State)
	}
	n.failures = nil
	for range 2 { // the second time it has stopped already
		if err := d.StopWorker(ctx, item, "", domain.WorkerStopGrace); err != nil || vm.State != "stopped" {
			t.Fatalf("err = %v, state = %s", err, vm.State)
		}
	}
	rc, err := d.WorkerLogs(ctx, item, "", domain.WorkerLogsOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if b, _ := io.ReadAll(rc); string(b) != "working\nsummary\n" {
		t.Errorf("log = %q", b)
	}
	if n.drives["wrk-wi-6a4d6f5f"] == nil {
		t.Error("the stop removed the workspace")
	}

	if err := d.TeardownWorker(ctx, item, n.srv.URL); err != nil || len(n.vms) != 0 {
		t.Fatalf("teardown: %v, vms = %v", err, n.vms)
	}
	for _, b := range n.stopBodies {
		if b != `{"grace_sec":10}` {
			t.Errorf("stop body = %q", b)
		}
	}
	if len(n.stopBodies) != 3 {
		t.Errorf("stops = %d, want 3", len(n.stopBodies))
	}
}

// The runtime answers a stop only when the worker has ended, so a long grace must
// outlast the client's usual timeout.
func TestWorker_StopWithLongGraceOutlastsClientTimeout(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	if _, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(t.Context(), workerSpec("")); err != nil {
		t.Fatal(err)
	}
	inner := n.srv.Config.Handler
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stop") {
			time.Sleep(600 * time.Millisecond)
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(slow.Close)
	d := New(Config{BaseURLs: []string{slow.URL}, HTTPClient: &http.Client{Timeout: 300 * time.Millisecond}})
	if err := d.StopWorker(t.Context(), "wi_6a4d6f5f", "", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := n.stopBodies; len(got) != 1 || got[0] != `{"grace_sec":90}` {
		t.Errorf("stop bodies = %q", got)
	}
}

func TestWorker_RemoteDevices(t *testing.T) {
	devices := []domain.RemoteDeviceSelector{{Kind: "adb", Owner: "sub-kaz"}}
	t.Run("without devices nothing is sent", func(t *testing.T) {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		spec := workerSpec("")
		spec.Principal = "agt_flow_dev" // ignored without devices
		h, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"remote_devices", "principal"} {
			if _, sent := n.lastVM[k]; sent {
				t.Errorf("%s sent without remote devices: %v", k, n.lastVM[k])
			}
		}
		if h.RemoteDevices != nil || n.deviceLists != 0 {
			t.Errorf("handle leases = %+v, device lists read = %d", h.RemoteDevices, n.deviceLists)
		}
	})
	t.Run("an unreadable device list keeps the worker and records what was asked", func(t *testing.T) {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		n.failures = map[string]bool{"GET /v1/remote-devices": true}
		spec := workerSpec("")
		spec.RemoteDevices, spec.Principal = devices, "agt_flow_dev"
		h, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		if want := []domain.RemoteDeviceLease{{Kind: "adb", Owner: "sub-kaz"}}; !reflect.DeepEqual(h.RemoteDevices, want) {
			t.Fatalf("leases = %+v, want %+v", h.RemoteDevices, want)
		}
	})
	t.Run("devices and principal are sent and the lease is read", func(t *testing.T) {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		spec := workerSpec("")
		spec.RemoteDevices, spec.Principal = devices, "agt_flow_dev"
		h, err := New(Config{BaseURLs: []string{n.srv.URL}}).SpawnWorker(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := json.Marshal(n.lastVM["remote_devices"])
		if string(got) != `[{"kind":"adb","owner":"sub-kaz"}]` || n.lastVM["principal"] != "agt_flow_dev" {
			t.Fatalf("remote_devices = %s, principal = %v", got, n.lastVM["principal"])
		}
		if len(h.RemoteDevices) != 1 {
			t.Fatalf("leases = %+v", h.RemoteDevices)
		}
		l := h.RemoteDevices[0]
		if l.DeviceID != "rdev_1" || l.LeaseID != "lse_1" || l.Serial != "R5CT" || l.Owner != "sub-kaz" || l.LeasedAt == nil {
			t.Fatalf("lease = %+v", l)
		}
	})
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusConflict, domain.ErrRemoteDeviceBusy},
		{http.StatusNotFound, domain.ErrRemoteDeviceNotFound},
		{http.StatusForbidden, domain.ErrRemoteDeviceDenied},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			// Two nodes: a missing device must not read as a node to skip.
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			other := newStatefulNexus(t, "flow-state", "flow-secrets")
			n.deviceStatus, other.deviceStatus = tc.status, tc.status
			spec := workerSpec("")
			spec.RemoteDevices, spec.Principal = devices, "agt_flow_dev"
			_, err := New(Config{BaseURLs: []string{n.srv.URL, other.srv.URL}}).SpawnWorker(context.Background(), spec)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrWorkerCapacity) {
				t.Fatalf("err = %v must not read as a placement or capacity error", err)
			}
			if len(n.vms) != 0 || len(n.drives) != 2 || len(other.drives) != 2 {
				t.Fatalf("leftovers: vms=%d drives=%d/%d", len(n.vms), len(n.drives), len(other.drives))
			}
		})
	}
}
