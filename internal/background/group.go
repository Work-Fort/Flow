// SPDX-License-Identifier: Apache-2.0

// Package background tracks goroutines that a shutdown or a test waits for.
package background

import "sync"

// Group tracks running functions. Unlike with a sync.WaitGroup, Go may be called
// while another goroutine is in Wait, also when nothing runs, and a Group can be
// waited for any number of times. The zero Group is ready to use; it must not
// be copied after first use.
type Group struct {
	mu      sync.Mutex
	running int
	// idle is closed when running drops to 0. It is set while running > 0.
	idle chan struct{}
}

// Go runs f in a goroutine. f may call Go; then the Group stays busy until
// that function has returned, too.
func (g *Group) Go(f func()) {
	g.mu.Lock()
	if g.running == 0 {
		g.idle = make(chan struct{})
	}
	g.running++
	g.mu.Unlock()
	go func() {
		defer g.done()
		f()
	}()
}

func (g *Group) done() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running--
	if g.running == 0 {
		close(g.idle)
		g.idle = nil
	}
}

// Wait returns once nothing runs. Functions started after that moment are not
// waited for.
func (g *Group) Wait() {
	g.mu.Lock()
	idle := g.idle
	g.mu.Unlock()
	if idle != nil {
		<-idle
	}
}
