// SPDX-License-Identifier: Apache-2.0
package nexus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// BeforeStart runs once the VM is created and before it is started, and not
// for a worker that is running already.
func TestWorker_BeforeStart(t *testing.T) {
	n := newStatefulNexus(t, "flow-state", "flow-secrets")
	var order []string
	var place domain.WorkerPlacement
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/vms":
			order = append(order, "create")
		case strings.HasSuffix(r.URL.Path, "/start"):
			order = append(order, "start")
		}
		n.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	d := New(Config{BaseURLs: []string{srv.URL}})
	spec := workerSpec("")
	spec.BeforeStart = func(_ context.Context, at domain.WorkerPlacement) {
		order, place = append(order, "before"), at
	}
	for range 2 {
		if _, err := d.SpawnWorker(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"create", "before", "start"}; !slices.Equal(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	// The drive's ID, not its name, and the node's, not its URL.
	_, _, secrets := workerNames(spec.WorkItemID)
	if want := (domain.WorkerPlacement{NodeID: "node-1", SecretsDriveID: n.drives[secrets].ID}); place != want {
		t.Errorf("place = %+v, want %+v", place, want)
	}
}
