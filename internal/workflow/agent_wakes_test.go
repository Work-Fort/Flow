// SPDX-License-Identifier: Apache-2.0
package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

// roomWakes is an AgentWakes whose agents get up as soon as the fixture's node
// has a free slot, which they then use.
type roomWakes struct {
	f       *queueFixture
	waiting []string
	woken   []string
	stuck   bool // never gets up
}

func (r *roomWakes) RetryForRoom(context.Context) {
	r.f.l.mu.Lock()
	defer r.f.l.mu.Unlock()
	for !r.stuck && len(r.waiting) > 0 && len(r.f.l.status) < r.f.ll.limit {
		r.woken, r.waiting = append(r.woken, r.waiting[0]), r.waiting[1:]
		r.f.ll.limit-- // the agent takes the room
	}
}

func (r *roomWakes) Holding(context.Context) []string { return r.waiting }

func TestSpawnQueue_AgentWakesGoFirst(t *testing.T) {
	f := newQueueFixture(t, false)
	w := &roomWakes{f: f}
	f.svc.WithAgentWakes(w)
	f.start(t, "wi_a", domain.PriorityCritical)
	w.waiting = []string{"agent-x"}
	if info := f.info(t, "wi_a"); info.State != WorkerStateWaiting || info.SpawnQueue.Reason != "waiting for agent wake of agent-x" {
		t.Fatalf("info = %+v, queue = %+v", info, info.SpawnQueue)
	}

	// The only slot is freed: the agent gets it, although wi_a waited longer.
	f.ll.attempts = nil
	f.move(t, "wi_wk", "trn_df_review")
	wantIDs(t, "woken", w.woken, "agent-x")
	wantIDs(t, "started", f.ll.started)

	// With room again and no wake waiting, the worker starts.
	f.ll.limit = 1
	f.svc.RetryWorkerStarts()
	wantIDs(t, "started", f.ll.started, "wi_a")
	if info := f.info(t, "wi_a"); info.State != domain.WorkerStateRunning {
		t.Fatalf("state = %s", info.State)
	}
}

func TestSpawnQueue_NewStartWaitsForAgentWake(t *testing.T) {
	f := newQueueFixture(t, false)
	f.ll.limit = 10
	w := &roomWakes{f: f, waiting: []string{"agent-x"}, stuck: true}
	f.svc.WithAgentWakes(w)
	f.start(t, "wi_a", domain.PriorityNormal)
	wantIDs(t, "attempts", f.ll.attempts)
	wantIDs(t, "queue", f.queued(t), "wi_a")
	if info := f.info(t, "wi_a"); !strings.Contains(info.SpawnQueue.Reason, "agent-x") {
		t.Fatalf("reason = %q", info.SpawnQueue.Reason)
	}
	w.waiting = nil // woken, or the hold ended
	f.svc.RetryWorkerStarts()
	wantIDs(t, "started", f.ll.started, "wi_a")
	f.start(t, "wi_b", domain.PriorityNormal) // no wake waits: not queued
	wantIDs(t, "started", f.ll.started, "wi_a", "wi_b")
}
