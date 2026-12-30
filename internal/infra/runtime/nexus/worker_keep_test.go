// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	keptVM   = "worker-wi-6a4d6f5f"
	keptWork = "wrk-wi-6a4d6f5f"
	keptSec  = "sec-wi-6a4d6f5f"
)

// releasedWorker runs a worker on n, lets it exit and releases
// it. It returns the spec of the next worker and the ID of the kept drive.
func releasedWorker(t *testing.T, d *Driver, n *statefulNexus) (domain.WorkerSpec, string) {
	t.Helper()
	ctx := context.Background()
	h, err := d.SpawnWorker(ctx, workerSpec(n.srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	n.vms[keptVM].State = "stopped"
	id := n.drives[keptWork].ID
	n.mu.Unlock()
	for range 2 { // safe to repeat
		if err := d.ReleaseWorker(ctx, "wi_6a4d6f5f", ""); err != nil {
			t.Fatalf("ReleaseWorker: %v", err)
		}
	}
	if len(n.vms) != 0 || n.drives[keptSec] != nil || n.drives[keptWork] == nil || n.drives[keptWork].VMID != "" {
		t.Fatalf("after the release: vms %v, drives %v", n.vms, n.drives)
	}
	n.cloned = nil
	spec := workerSpec("")
	spec.KeepWorkspace, spec.WorkspaceNode = true, h.Node
	return spec, id
}

func twoNodes(t *testing.T) (a, b *statefulNexus, d *Driver) {
	t.Helper()
	a, b = newStatefulNexus(t, "flow-state", "flow-secrets"), newStatefulNexus(t, "flow-state", "flow-secrets")
	return a, b, New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}})
}

func TestWorker_KeptDriveIsReused(t *testing.T) {
	a, b, d := twoNodes(t)
	spec, id := releasedWorker(t, d, b)
	b.lastVM = nil
	// An older copy on another node is not the workspace, and goes.
	a.drives[keptWork] = &fakeDrive{ID: "d_old", Name: keptWork}

	h, err := d.SpawnWorker(context.Background(), spec)
	if err != nil || h.Node != b.srv.URL {
		t.Fatalf("handle = %+v, %v; want the node with the drive", h, err)
	}
	if !slices.Equal(b.cloned, []string{"d_flow-secrets"}) || len(a.cloned) != 0 || a.drives[keptWork] != nil {
		t.Errorf("cloned %v and %v, drives of the other node %v", a.cloned, b.cloned, a.drives)
	}
	checkLabels(t, b)
	if w := b.drives[keptWork]; w.ID != id || w.VMID != h.VMID || w.ReadOnly {
		t.Errorf("work drive = %+v, want %s attached to %s", w, id, h.VMID)
	}
	if err := d.TeardownWorker(context.Background(), "wi_6a4d6f5f", ""); err != nil || len(b.drives) != 2 {
		t.Errorf("after the teardown: %v, drives %v", err, b.drives)
	}
}

func TestWorker_KeptDriveSurvivesFailedStarts(t *testing.T) {
	for name, tc := range map[string]struct {
		fail func(n *statefulNexus)
		want error
	}{
		"node full": {func(n *statefulNexus) { n.refuseVM = "vm count quota exceeded (2 > 1)" }, domain.ErrWorkerCapacity},
		"short of memory at start": {func(n *statefulNexus) {
			n.unavailable = map[string]string{"start": `{"code":"insufficient_capacity"}`}
		}, domain.ErrWorkerCapacity},
		"no account folder": {func(n *statefulNexus) { n.noFolder, n.noFolderAtStart = missingFolder, true }, domain.ErrCredentialShareRefused},
		"drive lookup fails": {func(n *statefulNexus) {
			n.failures = map[string]bool{"GET /v1/drives/" + keptWork: true}
		}, domain.ErrRuntimeUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			a, b, d := twoNodes(t)
			spec, id := releasedWorker(t, d, b)
			spec.CredentialShare = "workfort-auth/acct"
			tc.fail(b)
			_, err := d.SpawnWorker(context.Background(), spec)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			var full *domain.WorkerCapacityError
			if errors.As(err, &full) && !slices.Equal(full.Nodes, []string{b.srv.URL}) {
				t.Errorf("waits for %v, want only the node with the drive", full.Nodes)
			}
			if len(a.vms)+len(b.vms) != 0 || len(a.drives) != 2 || len(b.drives) != 3 || b.drives[keptWork].ID != id || b.drives[keptWork].VMID != "" {
				t.Errorf("left: vms %v %v, drives %v %v", a.vms, b.vms, a.drives, b.drives)
			}

			b.refuseVM, b.unavailable, b.noFolder, b.failures = "", nil, "", nil
			if _, err := d.SpawnWorker(context.Background(), spec); err != nil || b.drives[keptWork].ID != id {
				t.Errorf("retry: %v, drive %+v", err, b.drives[keptWork])
			}
		})
	}
}

func TestWorker_KeptDriveNodeDown(t *testing.T) {
	a, b, d := twoNodes(t)
	spec, _ := releasedWorker(t, d, b)
	b.srv.Close()
	for _, node := range []string{spec.WorkspaceNode, ""} { // known, and unknown
		spec.WorkspaceNode = node
		_, err := d.SpawnWorker(context.Background(), spec)
		if !errors.Is(err, domain.ErrRuntimeUnavailable) || errors.Is(err, domain.ErrWorkspaceLost) {
			t.Errorf("node %q: err = %v, want unavailable", node, err)
		}
	}
	if len(a.vms) != 0 || len(a.drives) != 2 {
		t.Errorf("started elsewhere: vms %v, drives %v", a.vms, a.drives)
	}
}

func TestWorker_KeptDriveLost(t *testing.T) {
	ctx := context.Background()
	wantLost := func(t *testing.T, d *Driver, spec domain.WorkerSpec, nodes ...*statefulNexus) {
		t.Helper()
		if _, err := d.SpawnWorker(ctx, spec); !errors.Is(err, domain.ErrWorkspaceLost) {
			t.Fatalf("err = %v, want ErrWorkspaceLost", err)
		}
		for _, n := range nodes {
			if len(n.vms) != 0 || len(n.drives) != 2 {
				t.Errorf("left: vms %v, drives %v", n.vms, n.drives)
			}
		}
	}
	t.Run("deleted", func(t *testing.T) {
		a, b, d := twoNodes(t)
		spec, _ := releasedWorker(t, d, b)
		delete(b.drives, keptWork)
		wantLost(t, d, spec, a, b)
		spec.WorkspaceNode = ""
		wantLost(t, d, spec, a, b)
	})
	t.Run("node no longer configured", func(t *testing.T) {
		a, b, d := twoNodes(t)
		spec, _ := releasedWorker(t, d, b)
		wantLost(t, New(Config{BaseURLs: []string{a.srv.URL}}), spec, a)
	})
}

// The unpushed work is on the node of the earlier worker, whatever the config
// says by now.
func TestWorker_KeptDriveOutlivesConfigChange(t *testing.T) {
	for name, change := range map[string]func(*domain.WorkerSpec, string){
		"node_url":  func(s *domain.WorkerSpec, other string) { s.NodeURL = other },
		"node_urls": func(s *domain.WorkerSpec, other string) { s.NodeURLs = []string{other} },
	} {
		t.Run(name, func(t *testing.T) {
			a, b, d := twoNodes(t)
			spec, id := releasedWorker(t, d, b)
			change(&spec, a.srv.URL)
			if h, err := d.SpawnWorker(context.Background(), spec); err != nil || h.Node != b.srv.URL || b.drives[keptWork].ID != id {
				t.Errorf("handle = %+v, %v; want the node with the drive", h, err)
			}
		})
	}
}

func TestWorker_NodeURLs(t *testing.T) {
	ctx := context.Background()
	a, b, _ := twoNodes(t)
	c := newStatefulNexus(t, "flow-state", "flow-secrets")
	d := New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL, c.srv.URL}})
	spec := workerSpec("")
	spec.NodeURLs = []string{b.srv.URL + "/", c.srv.URL}
	b.refuseVM = "vm count quota exceeded (2 > 1)"
	h, err := d.SpawnWorker(ctx, spec)
	if err != nil || h.Node != c.srv.URL || len(a.vms) != 0 {
		t.Fatalf("handle = %+v, %v; want the listed node with room", h, err)
	}
	// Remains on another node do not hide the running worker.
	a.vms[keptVM] = &fakeVM{ID: "vm_old", Name: keptVM, State: "stopped"}
	if st, err := d.InspectWorker(ctx, spec.WorkItemID, ""); err != nil || st.Node != c.srv.URL {
		t.Errorf("status = %+v, %v; want the running one", st, err)
	}
	spec.NodeURLs = nil
	if again, err := d.SpawnWorker(ctx, spec); err != nil || again.VMID != h.VMID || again.Node != h.Node {
		t.Errorf("second start = %+v, %v; want the running worker", again, err)
	}
	for name, s := range map[string]domain.WorkerSpec{
		"unknown": {NodeURLs: []string{a.srv.URL, "http://x"}},
		"empty":   {NodeURLs: []string{""}},
		"both":    {NodeURL: a.srv.URL, NodeURLs: []string{a.srv.URL}},
	} {
		bad := workerSpec(s.NodeURL)
		bad.NodeURLs = s.NodeURLs
		if _, err := d.SpawnWorker(ctx, bad); !errors.Is(err, domain.ErrValidation) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCredentialShareError_Code(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"code":                  {`{"status":400,"code":"share_subpath_not_found","detail":"reworded"}`, true},
		"text of older Nexus":   {`{"status":400,"detail":"host share \"workfort-auth/acct\": directory \"/srv/workfort/auth/acct\" does not exist: create it"}`, true},
		"other code, same text": {`{"status":400,"code":"share_denied","detail":"host share \"workfort-auth/acct\": directory \"/srv/workfort/auth/acct\" does not exist: create it"}`, false},
		"neither":               {`{"status":400,"detail":"bad request"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			err := New(Config{BaseURLs: []string{srv.URL}}).postJSON(context.Background(), "/v1/vms", nil, nil)
			if got := errors.Is(credentialShareError(err, "workfort-auth/acct"), domain.ErrCredentialShareRefused); got != tc.want {
				t.Errorf("refused = %v, want %v (%v)", got, tc.want, err)
			}
			if errors.Is(credentialShareError(err, "workfort-auth"), domain.ErrCredentialShareRefused) {
				t.Error("a share without a folder was taken for a missing folder")
			}
		})
	}
}
