// SPDX-License-Identifier: Apache-2.0
package background

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestGroup_WaitsForNestedWork(t *testing.T) {
	var g Group
	g.Wait() // nothing runs
	for range 3 {
		release, waited := make(chan struct{}), make(chan struct{})
		var done atomic.Bool
		g.Go(func() {
			g.Go(func() {
				<-release
				done.Store(true)
			})
		})
		go func() {
			defer close(waited)
			g.Wait()
			if !done.Load() {
				t.Error("Wait returned while nested work ran")
			}
		}()
		select {
		case <-waited:
			t.Error("Wait did not wait")
		case <-time.After(10 * time.Millisecond):
		}
		close(release)
		<-waited
	}
}

// With a sync.WaitGroup this fails under -race.
func TestGroup_GoDuringWait(t *testing.T) {
	var g Group
	var ran atomic.Int64
	const n = 1000
	started := make(chan struct{})
	go func() {
		defer close(started)
		for range n {
			g.Go(func() { ran.Add(1) })
		}
	}()
	for range n {
		g.Wait()
	}
	<-started
	g.Wait()
	if got := ran.Load(); got != n {
		t.Errorf("ran = %d, want %d", got, n)
	}
}
