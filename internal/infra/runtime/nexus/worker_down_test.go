// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// flakyNexus passes requests to a fake Nexus until it is down. With dieOnStart
// it goes down right after it started a VM, before it answers.
func flakyNexus(t *testing.T, n *statefulNexus) (url string, down, dieOnStart *atomic.Bool) {
	t.Helper()
	down, dieOnStart = &atomic.Bool{}, &atomic.Bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			panic(http.ErrAbortHandler) // drops the connection
		}
		if dieOnStart.Load() && strings.HasSuffix(r.URL.Path, "/start") {
			n.serve(httptest.NewRecorder(), r)
			down.Store(true)
			panic(http.ErrAbortHandler)
		}
		n.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, down, dieOnStart
}

// A worker that may run on a node that went away is not started elsewhere too.
func TestWorker_LostStartAnswerCreatesNoSecondVM(t *testing.T) {
	ctx := context.Background()
	a, b := newStatefulNexus(t, "flow-state", "flow-secrets"), newStatefulNexus(t, "flow-state", "flow-secrets")
	urlA, down, dieOnStart := flakyNexus(t, a)
	dieOnStart.Store(true)
	d := New(Config{BaseURLs: []string{urlA, b.srv.URL}})
	for i := range 2 {
		if _, err := d.SpawnWorker(ctx, workerSpec("")); !errors.Is(err, domain.ErrRuntimeUnavailable) {
			t.Fatalf("attempt %d: err = %v, want ErrRuntimeUnavailable", i, err)
		}
	}
	if len(a.vms) != 1 || len(b.vms) != 0 {
		t.Fatalf("vms = %v and %v", a.vms, b.vms)
	}
	dieOnStart.Store(false)
	down.Store(false)
	h, err := d.SpawnWorker(ctx, workerSpec(""))
	if err != nil || h.Node != urlA || len(a.vms) != 1 || len(b.vms) != 0 {
		t.Fatalf("handle = %+v, %v; vms %v and %v; want the running worker", h, err, a.vms, b.vms)
	}
}

func TestWorker_MissingMasterDriveOnEveryNodeIsNotAnOutage(t *testing.T) {
	a, b := newStatefulNexus(t), newStatefulNexus(t)
	_, err := New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}}).SpawnWorker(context.Background(), workerSpec(""))
	if !errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	b.srv.Close()
	_, err = New(Config{BaseURLs: []string{a.srv.URL, b.srv.URL}}).SpawnWorker(context.Background(), workerSpec(""))
	if !errors.Is(err, domain.ErrRuntimeUnavailable) {
		t.Fatalf("one node down: err = %v, want ErrRuntimeUnavailable", err)
	}
}

func TestWorker_TeardownReportsAnOutage(t *testing.T) {
	ctx := context.Background()
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	url, down, _ := flakyNexus(t, n)
	d := New(Config{BaseURLs: []string{url}})
	spec := workerSpec("")
	if _, err := d.SpawnWorker(ctx, spec); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	for name, remove := range map[string]func(context.Context, string, string) error{"teardown": d.TeardownWorker, "release": d.ReleaseWorker} {
		if err := remove(ctx, spec.WorkItemID, ""); !errors.Is(err, domain.ErrRuntimeUnavailable) {
			t.Fatalf("%s: err = %v, want ErrRuntimeUnavailable", name, err)
		}
	}
	down.Store(false)
	if err := d.TeardownWorker(ctx, spec.WorkItemID, ""); err != nil || len(n.vms) != 0 {
		t.Fatalf("err = %v, vms = %v", err, n.vms)
	}
}
