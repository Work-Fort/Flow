// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

const (
	testItem  = "wi_6a4d6f5f"
	testClone = "sec-wi-6a4d6f5f"
	delClone  = "DELETE /v1/drives/" + testClone
)

func TestSecretsClone_HandleNamesSourceAndClone(t *testing.T) {
	for _, ref := range []string{"flow-secrets", "d_flow-secrets"} {
		n := newStatefulNexus(t, "flow-state", "flow-secrets")
		d := nodeDriver(n)
		spec := workerSpec("")
		spec.SecretsDrive = ref
		h, err := d.SpawnWorker(context.Background(), spec)
		if err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		c, cloned := *n.drives[testClone], slices.Clone(n.cloned)
		n.mu.Unlock()
		if h.SecretsSourceDriveID != "d_flow-secrets" || h.SecretsCloneDriveID != c.ID || h.SecretsDrive != testClone || h.Node != n.srv.URL || h.RolledBackClones != nil {
			t.Errorf("%s: handle = %+v, clone %+v", ref, h, c)
		}
		if !slices.Contains(cloned, "d_flow-secrets") || c.VMID != h.VMID || !c.ReadOnly {
			t.Errorf("%s: cloned %v, clone %+v", ref, cloned, c)
		}
		// A worker that runs already does not tell its source.
		again, err := d.SpawnWorker(context.Background(), spec)
		if err != nil || again.SecretsCloneDriveID != c.ID || again.SecretsSourceDriveID != "" {
			t.Errorf("%s: adopted handle = %+v, %v", ref, again, err)
		}
	}
}

func TestSecretsClone_FailedStart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		breakIt func(*statefulNexus)
		vm      bool
		deleted bool
	}{
		{name: "create refused", breakIt: func(n *statefulNexus) { n.refuseVM = "image not permitted" }, deleted: true},
		{name: "start fails", breakIt: func(n *statefulNexus) { n.failStart = true }, vm: true, deleted: true},
		{name: "attach fails", breakIt: func(n *statefulNexus) {
			n.failures = map[string]bool{"POST /v1/drives/" + testClone + "/attach": true}
		}, vm: true, deleted: true},
	} {
		for _, leak := range []bool{false, true} {
			name := tc.name
			if leak {
				name += ", clone not deleted"
			}
			t.Run(name, func(t *testing.T) {
				n := newStatefulNexus(t, "flow-state", "flow-secrets")
				tc.breakIt(n)
				d := nodeDriver(n)
				if leak {
					// Only the rollback's delete fails, not the cleanup before the start.
					d = New(Config{BaseURLs: []string{failAfterClone(t, n)}})
				}
				_, err := d.SpawnWorker(context.Background(), workerSpec(""))
				var failed *domain.WorkerSpawnError
				if !errors.As(err, &failed) || len(failed.Clones) != 1 {
					t.Fatalf("err = %v, want one clone", err)
				}
				c := failed.Clones[0]
				if c.SourceDriveID != "d_flow-secrets" || c.Drive != testClone || c.DriveID == "" || c.Node == "" || (c.VMID != "") != tc.vm {
					t.Errorf("clone = %+v", c)
				}
				if left := n.hasDrive(testClone); c.Deleted == leak || left != leak {
					t.Errorf("deleted = %v, still there = %v, want leak %v", c.Deleted, left, leak)
				}
				if leak != strings.Contains(err.Error(), "cleanup of /v1/drives/"+testClone+" also failed") {
					t.Errorf("err = %v", err)
				}
			})
		}
	}
}

// hasDrive reports whether the drive exists. It takes n.mu, because a request
// may still be served in another goroutine.
func (n *statefulNexus) hasDrive(name string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.drives[name] != nil
}

// failAfterClone serves n, but refuses to delete the secrets clone once it exists.
func failAfterClone(t *testing.T, n *statefulNexus) string {
	t.Helper()
	return proxyNexus(t, func(w http.ResponseWriter, r *http.Request) {
		if n.hasDrive(testClone) && r.Method+" "+r.URL.Path == delClone {
			http.Error(w, "busy", http.StatusInternalServerError)
			return
		}
		n.serve(w, r)
	})
}

func proxyNexus(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv.URL
}

// A clone whose answer was lost exists all the same, and is removed too.
func TestSecretsClone_LostCloneAnswer(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	url := proxyNexus(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/drives/clone" {
			n.serve(w, r)
			return
		}
		rec := httptest.NewRecorder()
		n.serve(rec, r)
		if n.hasDrive(testClone) {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
	_, err := New(Config{BaseURLs: []string{url}}).SpawnWorker(context.Background(), workerSpec(""))
	var failed *domain.WorkerSpawnError
	n.mu.Lock()
	defer n.mu.Unlock()
	if !errors.Is(err, domain.ErrRuntimeUnavailable) || !errors.As(err, &failed) || len(failed.Clones) != 1 || !failed.Clones[0].Deleted || len(n.drives) != 2 {
		t.Fatalf("err = %v, drives %v", err, n.drives)
	}
}

func TestSecretsClone_EveryNodeIsReported(t *testing.T) {
	a, b := newStatefulNexus(t, "flow-state", "flow-secrets"), newStatefulNexus(t, "flow-state", "flow-secrets")
	a.refuseVM = "vm count quota exceeded (17 > 16)"
	h, err := nodeDriver(a, b).SpawnWorker(context.Background(), workerSpec(""))
	if err != nil || h.Node != b.srv.URL || len(h.RolledBackClones) != 1 || h.RolledBackClones[0].Node != a.srv.URL || !h.RolledBackClones[0].Deleted {
		t.Fatalf("handle = %+v, %v", h, err)
	}

	b2 := newStatefulNexus(t, "flow-state", "flow-secrets")
	b2.refuseVM = a.refuseVM
	_, err = nodeDriver(a, b2).SpawnWorker(context.Background(), workerSpec(""))
	var failed *domain.WorkerSpawnError
	if !errors.Is(err, domain.ErrWorkerCapacity) || !errors.As(err, &failed) || len(failed.Clones) != 2 {
		t.Fatalf("err = %v", err)
	}
}

// The start is refused before anything is cloned unless the source is exactly known.
func TestSecretsClone_UnclearSourceFailsClosed(t *testing.T) {
	const get = "GET /v1/drives/flow-secrets"
	for name, answer := range map[string]struct {
		code int
		body any
	}{
		"missing":       {404, nil},
		"ambiguous":     {409, nil},
		"error":         {500, nil},
		"no id":         {200, map[string]string{"name": "flow-secrets"}},
		"no name":       {200, map[string]string{"id": "d_1"}},
		"another drive": {200, map[string]string{"id": "d_1", "name": "pylon-secrets"}},
	} {
		t.Run(name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			url := proxyNexus(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path != get {
					n.serve(w, r)
					return
				}
				w.WriteHeader(answer.code)
				_ = json.NewEncoder(w).Encode(answer.body)
			})
			_, err := New(Config{BaseURLs: []string{url}}).SpawnWorker(context.Background(), workerSpec(""))
			n.mu.Lock()
			defer n.mu.Unlock()
			if err == nil || !strings.Contains(err.Error(), "secrets drive") || len(n.cloned) != 0 || len(n.vms) != 0 {
				t.Fatalf("err = %v, cloned %v, vms %v", err, n.cloned, n.vms)
			}
		})
	}
}

// A clone that Nexus does not identify, or that is not where its source is, is
// removed and never attached.
func TestSecretsClone_UnclearCloneFailsClosed(t *testing.T) {
	for name, clone := range map[string]map[string]string{
		"no id":        {},
		"another node": {"id": "d_new", "node_id": "node-b"},
	} {
		t.Run(name, func(t *testing.T) {
			n := newStatefulNexus(t, "flow-state", "flow-secrets")
			url := proxyNexus(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method+" "+r.URL.Path == "GET /v1/drives/flow-secrets" {
					_ = json.NewEncoder(w).Encode(map[string]string{"id": "d_flow-secrets", "name": "flow-secrets", "node_id": "node-a"})
					return
				}
				rec := httptest.NewRecorder()
				n.serve(rec, r)
				w.WriteHeader(rec.Code)
				if r.URL.Path == "/v1/drives/clone" && n.hasDrive(testClone) {
					_ = json.NewEncoder(w).Encode(clone)
					return
				}
				_, _ = w.Write(rec.Body.Bytes())
			})
			_, err := New(Config{BaseURLs: []string{url}}).SpawnWorker(context.Background(), workerSpec(""))
			var failed *domain.WorkerSpawnError
			n.mu.Lock()
			defer n.mu.Unlock()
			if !errors.As(err, &failed) || !failed.Clones[0].Deleted || len(n.drives) != 2 || n.lastVM != nil {
				t.Fatalf("err = %v, drives %v, vm %v", err, n.drives, n.lastVM)
			}
		})
	}
}

func TestSecretsClone_RemovalIsReported(t *testing.T) {
	ctx := context.Background()
	for _, keep := range []bool{false, true} {
		empty, n := newStatefulNexus(t), newStatefulNexus(t, "flow-state", "flow-secrets")
		d := nodeDriver(empty, n)
		h, err := d.SpawnWorker(ctx, workerSpec(""))
		if err != nil {
			t.Fatal(err)
		}
		n.mu.Lock()
		n.failures = map[string]bool{delClone: true}
		n.mu.Unlock()
		want := &domain.SecretsClone{Drive: testClone, DriveID: h.SecretsCloneDriveID, Node: n.srv.URL}
		if c, err := d.RemoveWorker(ctx, testItem, "", keep); err == nil || !reflect.DeepEqual(c, want) {
			t.Errorf("keep %v, failed delete: %+v, %v; want %+v", keep, c, err, want)
		}
		n.mu.Lock()
		n.failures = nil
		n.mu.Unlock()
		want.Deleted = true
		if c, err := d.RemoveWorker(ctx, testItem, "", keep); err != nil || !reflect.DeepEqual(c, want) {
			t.Errorf("keep %v: %+v, %v; want %+v", keep, c, err, want)
		}
		n.mu.Lock()
		if _, left := n.drives["wrk-wi-6a4d6f5f"]; left != keep || n.drives[testClone] != nil {
			t.Errorf("keep %v: drives %v", keep, n.drives)
		}
		n.mu.Unlock()
		// Already gone.
		if c, err := d.RemoveWorker(ctx, testItem, n.srv.URL, keep); err != nil || !c.Deleted || c.DriveID != "" || c.Node != n.srv.URL {
			t.Errorf("keep %v, repeated: %+v, %v", keep, c, err)
		}
	}

	// A node that does not answer may still have the clone.
	n := newStatefulNexus(t)
	url, down, _ := flakyNexus(t, n)
	down.Store(true)
	if c, err := New(Config{BaseURLs: []string{url}}).RemoveWorker(ctx, testItem, "", false); !errors.Is(err, domain.ErrRuntimeUnavailable) || c.Deleted || c.Node != url {
		t.Errorf("node down: %+v, %v", c, err)
	}
	if c, err := nodeDriver(n).RemoveWorker(ctx, testItem, "http://gone:8377", false); !errors.Is(err, domain.ErrValidation) || c.Deleted || c.Node != "http://gone:8377" {
		t.Errorf("unknown node: %+v, %v", c, err)
	}
}
