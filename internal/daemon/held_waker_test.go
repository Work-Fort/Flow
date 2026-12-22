// SPDX-License-Identifier: Apache-2.0
package daemon

import (
	"context"
	"testing"

	"github.com/Work-Fort/Flow/internal/domain"
)

type fakeHolds map[string]bool

func (f fakeHolds) AgentHeld(_ context.Context, id string) (string, bool) {
	return "agent:" + id + " is held", f[id]
}

type countingWaker struct{ calls int }

func (w *countingWaker) WakeAgent(_ context.Context, req domain.WakeAgentRequest) (domain.WakeAgentResult, error) {
	w.calls++
	return domain.WakeAgentResult{Status: domain.WakeStatusWaking, AgentID: req.AgentID}, nil
}

func TestHeldWaker(t *testing.T) {
	next, holds := &countingWaker{}, fakeHolds{"ag_1": true}
	w := heldWaker{next: next, svc: holds}
	res, err := w.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "ag_1"})
	if err != nil || res.Status != domain.WakeStatusHeld || next.calls != 0 {
		t.Fatalf("held: %+v %v calls=%d", res, err, next.calls)
	}
	delete(holds, "ag_1")
	res, err = w.WakeAgent(context.Background(), domain.WakeAgentRequest{AgentID: "ag_1"})
	if err != nil || res.Status != domain.WakeStatusWaking || next.calls != 1 {
		t.Fatalf("released: %+v %v calls=%d", res, err, next.calls)
	}
}
