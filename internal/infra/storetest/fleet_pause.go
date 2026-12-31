// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunFleetPause runs the FleetPauseStore contract tests.
func RunFleetPause(t *testing.T, open func(t *testing.T) domain.Store) {
	ctx := context.Background()
	s := open(t)
	if _, err := s.GetFleetPause(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("before the first: %v", err)
	}
	done := uint64(1<<64 - 1)
	for _, p := range []domain.FleetPause{
		{Revision: 3, Fort: domain.AgentPauseState{Paused: true, Mode: domain.AgentPauseImmediate, LastStopRevision: 3, Reason: "stop"}},
		{Revision: done, Teams: map[string]domain.AgentPauseState{"tm_1": {Paused: true, Mode: domain.AgentPauseAfterTurn}}, StopsDone: &done},
	} {
		if err := s.PutFleetPause(ctx, p); err != nil {
			t.Fatal(err)
		}
		if got, err := s.GetFleetPause(ctx); err != nil || !reflect.DeepEqual(*got, p) {
			t.Fatalf("got %+v, %v; want %+v", got, err, p)
		}
	}

	if _, err := s.GetWorkerPauseHold(ctx, "wi_1"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no hold: %v", err)
	}
	gen := uint32(1<<32 - 1)
	h := domain.WorkerPauseHold{WorkItemID: "wi_1", VMID: "vm_1", CreatedAt: time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)}
	other := domain.WorkerPauseHold{WorkItemID: "wi_2", CreatedAt: h.CreatedAt}
	for _, put := range []domain.WorkerPauseHold{h, other} {
		if err := s.PutWorkerPauseHold(ctx, put); err != nil {
			t.Fatal(err)
		}
	}
	h.VMGeneration, h.NexusHoldID, h.VMPaused = &gen, "hld_1", true
	if err := s.PutWorkerPauseHold(ctx, h); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetWorkerPauseHold(ctx, "wi_1"); err != nil || !reflect.DeepEqual(*got, h) {
		t.Fatalf("got %+v, %v; want %+v", got, err, h)
	}
	if got, err := s.ListWorkerPauseHolds(ctx); err != nil || !reflect.DeepEqual(got, []domain.WorkerPauseHold{h, other}) {
		t.Fatalf("list = %+v, %v", got, err)
	}
	for range 2 { // deleting none is no error
		if err := s.DeleteWorkerPauseHold(ctx, "wi_1"); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.ListWorkerPauseHolds(ctx); err != nil || len(got) != 1 {
		t.Fatalf("list after the deletion = %+v, %v", got, err)
	}
}
