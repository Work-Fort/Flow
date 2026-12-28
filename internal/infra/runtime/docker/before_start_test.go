// SPDX-License-Identifier: Apache-2.0
package docker

import (
	"context"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// BeforeStart runs once the container is created and before it is started, and
// not for a worker that is running already.
func TestSpawnWorker_BeforeStart(t *testing.T) {
	f, sock := newFakeEngine(t)
	d := newTestDriver(t, sock, nil)
	spec, calls := testSpec(), 0
	spec.BeforeStart = func(context.Context, domain.WorkerPlacement) {
		calls++
		if c := f.containers[testContainer]; c == nil || c.status == "running" {
			t.Errorf("container = %+v, want it created and not started", c)
		}
	}
	for range 2 {
		if _, err := d.SpawnWorker(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 {
		t.Errorf("called %d times, want once", calls)
	}
}
