// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// stuckNexus serves n, but answers the requests in broken ("METHOD /path") with
// their handler. It records the path of every drive deletion.
type stuckNexus struct {
	*statefulNexus
	url string

	mu      sync.Mutex
	broken  map[string]http.HandlerFunc
	deleted []string
}

func newStuckNexus(t *testing.T, n *statefulNexus) *stuckNexus {
	t.Helper()
	s := &stuckNexus{statefulNexus: n}
	s.url = proxyNexus(t, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		broken := s.broken[r.Method+" "+r.URL.Path]
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/drives/") {
			s.deleted = append(s.deleted, r.URL.Path)
		}
		s.mu.Unlock()
		if broken != nil {
			broken(w, r)
			return
		}
		n.serve(w, r)
	})
	return s
}

func (s *stuckNexus) setBroken(broken map[string]http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broken = broken
}

func (s *stuckNexus) driveDeletes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.deleted)
}

// leaveStale puts a worker that does not run on n, with both drives attached.
func leaveStale(n *statefulNexus, state string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.vms[keptVM] = &fakeVM{ID: "vm_old", Name: keptVM, State: state}
	n.drives[keptWork] = &fakeDrive{ID: "d_oldw", Name: keptWork, VMID: "vm_old"}
	n.drives[keptSec] = &fakeDrive{ID: "d_olds", Name: keptSec, VMID: "vm_old", ReadOnly: true}
}

func noAnswer(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

func answer(code int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "refused", code) }
}

const (
	stopStale   = "POST /v1/vms/" + keptVM + "/stop"
	deleteStale = "DELETE /v1/vms/" + keptVM
)

// outages are the ways in which the removal of a VM can end without a result.
var outages = map[string]map[string]http.HandlerFunc{
	"no answer":                           {deleteStale: noAnswer},
	"unavailable":                         {deleteStale: answer(http.StatusServiceUnavailable)},
	"stop unanswered, then still running": {stopStale: noAnswer, deleteStale: answer(http.StatusConflict)},
}

func wantOutage(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, domain.ErrRuntimeUnavailable) || errors.Is(err, domain.ErrInvalidState) {
		t.Errorf("err = %v, want only ErrRuntimeUnavailable", err)
	}
}

func TestWorker_StaleVMNotDeleted(t *testing.T) {
	ctx := context.Background()
	for name, broken := range outages {
		for _, state := range []string{"created", "stopped"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				a := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
				leaveStale(a.statefulNexus, state)
				a.setBroken(broken)

				d := New(Config{BaseURLs: []string{a.url}})
				_, err := d.SpawnWorker(ctx, workerSpec(""))
				wantOutage(t, err)

				// Without the master drive on the other node, waiting still helps.
				empty := newStatefulNexus(t)
				_, err = New(Config{BaseURLs: []string{a.url, empty.srv.URL}}).SpawnWorker(ctx, workerSpec(""))
				wantOutage(t, err)

				b := newStatefulNexus(t, "flow-state", "flow-secrets")
				h, err := New(Config{BaseURLs: []string{a.url, b.srv.URL}}).SpawnWorker(ctx, workerSpec(""))
				if err != nil || h.Node != b.srv.URL {
					t.Errorf("handle = %+v, %v; want the other node", h, err)
				}
				if got := a.driveDeletes(); len(got) != 0 || len(a.cloned) != 0 {
					t.Errorf("on the stuck node: deleted %v, cloned %v", got, a.cloned)
				}

				a.setBroken(nil)
				if h, err := d.SpawnWorker(ctx, workerSpec("")); err != nil || h.VMID == "vm_old" {
					t.Errorf("retry = %+v, %v; want a new worker", h, err)
				}
			})
		}
	}
}

// A drive that may be left is as much in the way of a new worker as a VM.
func TestWorker_StaleDriveNotDeleted(t *testing.T) {
	a := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
	leaveStale(a.statefulNexus, "stopped")
	a.setBroken(map[string]http.HandlerFunc{"DELETE /v1/drives/" + keptWork: noAnswer})
	_, err := New(Config{BaseURLs: []string{a.url}}).SpawnWorker(context.Background(), workerSpec(""))
	wantOutage(t, err)
	if len(a.cloned) != 0 {
		t.Errorf("cloned %v", a.cloned)
	}
}

func TestWorker_KeptDriveStaleVMNotDeleted(t *testing.T) {
	ctx := context.Background()
	for name, broken := range outages {
		t.Run(name, func(t *testing.T) {
			a := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
			b := newStatefulNexus(t, "flow-state", "flow-secrets")
			leaveStale(a.statefulNexus, "stopped")
			a.setBroken(broken)
			d := New(Config{BaseURLs: []string{a.url, b.srv.URL}})
			spec := workerSpec("")
			spec.KeepWorkspace, spec.WorkspaceNode = true, a.url
			_, err := d.SpawnWorker(ctx, spec)
			wantOutage(t, err)
			if got := a.driveDeletes(); len(got) != 0 || len(b.vms) != 0 || len(b.cloned) != 0 {
				t.Errorf("deleted %v; on the other node: vms %v, cloned %v", got, b.vms, b.cloned)
			}
			a.setBroken(nil)
			if h, err := d.SpawnWorker(ctx, spec); err != nil || h.Node != a.url || a.drives[keptWork].ID != "d_oldw" {
				t.Errorf("retry = %+v, %v, drive %+v; want the kept drive", h, err, a.drives[keptWork])
			}

			// Stuck remains on another node don't keep the worker from its workspace.
			c := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
			leaveStale(c.statefulNexus, "stopped")
			c.setBroken(broken)
			b.drives[keptWork] = &fakeDrive{ID: "d_kept", Name: keptWork}
			spec.WorkspaceNode = b.srv.URL
			h, err := New(Config{BaseURLs: []string{c.url, b.srv.URL}}).SpawnWorker(ctx, spec)
			if err != nil || h.Node != b.srv.URL || b.drives[keptWork].ID != "d_kept" {
				t.Errorf("handle = %+v, %v; want the node with the drive", h, err)
			}
		})
	}
}

// While the node that may run a worker is not cleared, no other node gets one.
func TestWorker_MaybeRunningSurvivesFailedCleanup(t *testing.T) {
	ctx := context.Background()
	for _, keep := range []bool{false, true} {
		a := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
		b := newStatefulNexus(t, "flow-state", "flow-secrets")
		leaveStale(a.statefulNexus, "created")
		a.setBroken(outages["no answer"])
		d := New(Config{BaseURLs: []string{a.url, b.srv.URL}})
		d.setMaybeRunning("wi_6a4d6f5f", a.url)
		spec := workerSpec("")
		if keep { // on the other node
			b.drives[keptWork] = &fakeDrive{ID: "d_kept", Name: keptWork}
			spec.KeepWorkspace, spec.WorkspaceNode = true, b.srv.URL
		}
		for range 2 {
			_, err := d.SpawnWorker(ctx, spec)
			wantOutage(t, err)
		}
		if got := d.maybeRunningOn("wi_6a4d6f5f"); got != a.url || len(b.vms) != 0 {
			t.Errorf("keep %v: may run on %q, vms of the other node %v", keep, got, b.vms)
		}
		a.setBroken(nil)
		if _, err := d.SpawnWorker(ctx, spec); err != nil || d.maybeRunningOn("wi_6a4d6f5f") != "" {
			t.Errorf("keep %v: retry: %v", keep, err)
		}
	}
}

func TestWorker_RemovalSkipsDrivesOfStuckVM(t *testing.T) {
	ctx := context.Background()
	for name, broken := range outages {
		t.Run(name, func(t *testing.T) {
			a := newStuckNexus(t, newStatefulNexus(t, "flow-state", "flow-secrets"))
			b := newStatefulNexus(t, "flow-state", "flow-secrets")
			leaveStale(a.statefulNexus, "stopped")
			b.drives[keptSec] = &fakeDrive{ID: "d_other", Name: keptSec}
			a.setBroken(broken)
			d := New(Config{BaseURLs: []string{a.url, b.srv.URL}})

			clone, err := d.RemoveWorker(ctx, "wi_6a4d6f5f", "", false)
			wantOutage(t, err)
			if want := (domain.SecretsClone{Drive: keptSec, DriveID: "d_olds", Node: a.url}); clone == nil || *clone != want {
				t.Errorf("clone = %+v, want %+v", clone, want)
			}
			wantOutage(t, d.TeardownWorker(ctx, "wi_6a4d6f5f", a.url))
			if got := a.driveDeletes(); len(got) != 0 || b.drives[keptSec] != nil {
				t.Errorf("deleted %v on the stuck node; drives of the other one %v", got, b.drives)
			}

			a.setBroken(nil)
			if clone, err := d.RemoveWorker(ctx, "wi_6a4d6f5f", "", false); err != nil || !clone.Deleted || len(a.drives) != 2 {
				t.Errorf("retry: %+v, %v, drives %v", clone, err, a.drives)
			}
		})
	}
}
