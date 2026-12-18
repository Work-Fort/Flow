// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"sync"
)

// Drains collects waits for background work that a graceful shutdown lets
// finish, such as rule runs: a run cut off by a shutdown is never retried.
type Drains struct {
	mu  sync.Mutex
	fns []func()
}

// Add registers a function that returns when its work is done.
func (d *Drains) Add(wait func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.fns = append(d.fns, wait)
}

// Wait waits for all registered work, or until ctx ends; it reports whether
// everything finished.
func (d *Drains) Wait(ctx context.Context) bool {
	d.mu.Lock()
	fns := append([]func(){}, d.fns...)
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, wait := range fns {
			wait()
		}
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}
