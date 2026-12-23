// SPDX-License-Identifier: Apache-2.0
package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Work-Fort/Flow/internal/domain"
)

// RunPendingWakes runs the PendingWakeStore contract tests.
func RunPendingWakes(t *testing.T, open func(t *testing.T) domain.Store) {
	s, ctx := open(t), context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	put := func(w domain.PendingWake) {
		t.Helper()
		if err := s.PutPendingWake(ctx, &w); err != nil {
			t.Fatal(err)
		}
	}
	same := func(got *domain.PendingWake, want domain.PendingWake) {
		t.Helper()
		g := *got
		for _, p := range []struct{ got, want *time.Time }{
			{&g.FirstSeen, &want.FirstSeen}, {&g.RequestedAt, &want.RequestedAt}, {&g.HoldSince, &want.HoldSince}, {&g.NextRetryAt, &want.NextRetryAt},
		} {
			if !p.got.Equal(*p.want) || p.got.IsZero() != p.want.IsZero() {
				t.Fatalf("time = %v, want %v in %+v", p.got, p.want, got)
			}
			*p.got = *p.want
		}
		if g != want {
			t.Fatalf("got  %+v\nwant %+v", g, want)
		}
	}
	young := domain.PendingWake{AgentID: "young", ID: "w1", FirstSeen: now, RequestedAt: now, NextRetryAt: now}
	old := domain.PendingWake{AgentID: "old", ID: "w2", Reason: "mention", Channel: "flow", Seq: 7, MessageID: 1 << 40, RequestedBy: "kaz",
		Status: domain.WakeStatusCapacityExceeded, LastError: "full", Failures: 2, FirstSeen: now.Add(-time.Hour), RequestedAt: now.Add(-time.Minute),
		HoldSince: now.Add(-30 * time.Minute), NextRetryAt: now.Add(time.Minute), Announced: true, HoldEnded: true}
	put(young)
	put(old)
	list, err := s.ListPendingWakes(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %v, %v", list, err)
	}
	same(list[0], old)
	same(list[1], young)

	old.ID, old.HoldSince, old.Status, old.Announced = "w3", time.Time{}, "", false
	put(old)
	got, err := s.GetPendingWake(ctx, "old")
	if err != nil {
		t.Fatal(err)
	}
	same(got, old)
	for range 2 { // deleting a missing record is fine
		if err := s.DeletePendingWake(ctx, "old"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.GetPendingWake(ctx, "old"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("after delete: err = %v, want ErrNotFound", err)
	}
	if list, err := s.ListPendingWakes(ctx); err != nil || len(list) != 1 {
		t.Fatalf("list after delete = %v, %v", list, err)
	}
}
