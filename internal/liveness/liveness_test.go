// SPDX-License-Identifier: Apache-2.0
package liveness_test

import (
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/liveness"
)

func TestLoops(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	l := liveness.NewWithClock(func() time.Time { return now })
	l.Add("b", 10*time.Second, time.Minute)
	l.Add("a", 0, time.Minute)
	l.Beat("unknown")

	check := func(wantAge time.Duration, wantStale bool) {
		t.Helper()
		got := l.List()
		if len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" {
			t.Fatalf("loops = %+v", got)
		}
		if got[0].Stale || got[0].Interval != 0 {
			t.Errorf("a switched-off loop is reported as %+v", got[0])
		}
		if got[1].Age != wantAge || got[1].Stale != wantStale {
			t.Errorf("loop b = %+v, want age %s, stale %v", got[1], wantAge, wantStale)
		}
	}
	// Before the first tick the age counts from the start.
	now = now.Add(90 * time.Second)
	check(90*time.Second, false)
	now = now.Add(time.Second)
	check(91*time.Second, true)
	if !l.List()[1].LastTick.IsZero() {
		t.Error("a loop that never ticked has a last tick")
	}
	l.Beat("b")
	check(0, false)
	now = now.Add(24 * time.Hour)
	check(24*time.Hour, true)
}

func TestNilLoopsIgnoreCalls(t *testing.T) {
	var l *liveness.Loops
	l.Add("a", time.Second, 0)
	l.Beat("a")
	if got := l.List(); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}
